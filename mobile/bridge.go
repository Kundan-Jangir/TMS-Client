package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	gotg "github.com/gotd/td/tg"

	"tms/internal/config"
	"tms/internal/db"
	"tms/internal/indexer"
	"tms/internal/server"
	"tms/internal/tg"
)

// Engine is the gomobile-friendly handle embedded in the Android Foreground Service.
// Exported methods stick to primitive types (string, int, error) as required by gomobile.
type Engine struct {
	mu    sync.Mutex
	cfg   *config.Config
	store *db.Store
	srv   *server.Server

	tgSrc    *tg.GotdSource
	tgCancel context.CancelFunc

	authState  string
	authError  string
	codeCh     chan string
	passCh     chan string
	scanning   bool
	scanStatus string
	indexed    int
}

// NewEngine initializes config and SQLite (WAL + FTS5) inside Android app's private filesDir.
func NewEngine(dataDir string) (*Engine, error) {
	if dataDir == "" {
		return nil, errors.New("dataDir is required")
	}
	cfg, err := config.LoadOrCreate(dataDir)
	if err != nil {
		return nil, err
	}
	store, err := db.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	return &Engine{
		cfg:       cfg,
		store:     store,
		srv:       server.New(cfg, store, tg.StubSource{}),
		authState: "idle",
		codeCh:    make(chan string, 1),
		passCh:    make(chan string, 1),
	}, nil
}

// Start launches the localhost HTTP server and auto-connects Telegram if a session already exists.
func (e *Engine) Start(listenAddr string) error {
	e.mu.Lock()
	if listenAddr != "" {
		e.cfg.ListenAddr = listenAddr
	}
	srv := e.srv
	hasCreds := e.cfg.APIID > 0 && e.cfg.APIHash != ""
	sessPath := filepath.Join(e.cfg.DataDir, "tg_session.json")
	e.mu.Unlock()

	go func() {
		_ = srv.Start()
	}()

	if hasCreds {
		if _, err := os.Stat(sessPath); err == nil {
			_ = e.StartTelegramLogin("")
		}
	}
	return nil
}

// Stop gracefully shuts down Telegram, the HTTP server, and SQLite.
func (e *Engine) Stop() error {
	e.mu.Lock()
	cancel := e.tgCancel
	e.tgCancel = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	ctx, cancelHTTP := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelHTTP()
	if e.srv != nil {
		_ = e.srv.Stop(ctx)
	}
	if e.store != nil {
		return e.store.Close()
	}
	return nil
}

// ConfigureTelegram persists API ID and API Hash into config.json.
func (e *Engine) ConfigureTelegram(apiID int, apiHash string) error {
	if apiID <= 0 || apiHash == "" {
		return errors.New("API ID and API Hash are required")
	}
	e.mu.Lock()
	e.cfg.APIID = apiID
	e.cfg.APIHash = apiHash
	err := e.cfg.Save()
	e.mu.Unlock()
	return err
}

// StartTelegramLogin connects gotd/td in the background and drives phone -> OTP -> 2FA flow.
func (e *Engine) StartTelegramLogin(phone string) error {
	e.mu.Lock()
	if e.cfg.APIID <= 0 || e.cfg.APIHash == "" {
		e.mu.Unlock()
		return errors.New("configure API ID and API Hash first")
	}
	if e.tgCancel != nil {
		e.tgCancel()
		e.tgCancel = nil
	}
	src, err := tg.NewGotdSource(e.cfg.APIID, e.cfg.APIHash, e.cfg.DataDir)
	if err != nil {
		e.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.tgSrc = src
	e.tgCancel = cancel
	e.authState = "connecting"
	e.authError = ""
	e.codeCh = make(chan string, 1)
	e.passCh = make(chan string, 1)
	e.srv.SetByteSource(src)
	prompt := &bridgePrompt{e: e, phone: phone}
	e.mu.Unlock()

	src.SetNewMessageHandler(func(msgCtx context.Context, chatID, msgID int64, doc *gotg.Document) {
		sourceKey := strconv.FormatInt(chatID, 10)
		_, _ = indexer.IndexDocument(msgCtx, e.store, src, sourceKey, chatID, msgID, doc)
	})

	go func() {
		err := src.Run(ctx, prompt, func(_ *gotg.Client) error {
			// Restore all previously scanned channel peers from SQLite so existing tracks
			// stream immediately after app restart with ZERO re-scan required!
			if sources, serr := e.store.ListSources(context.Background()); serr == nil {
				for _, s := range sources {
					if s.ChannelID != 0 && s.AccessHash != 0 {
						src.CacheChannelPeer(s.ChatID, s.ChannelID, s.AccessHash)
					}
				}
			}
			e.mu.Lock()
			e.authState = "ready"
			e.authError = ""
			e.mu.Unlock()
			return nil
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			e.mu.Lock()
			e.authState = "error"
			e.authError = err.Error()
			e.mu.Unlock()
		}
	}()
	return nil
}

// SubmitTelegramCode delivers the OTP code to the active login flow.
func (e *Engine) SubmitTelegramCode(code string) {
	e.mu.Lock()
	ch := e.codeCh
	e.mu.Unlock()
	select {
	case ch <- code:
	default:
	}
}

// SubmitTelegramPassword delivers the 2FA cloud password to the active login flow.
func (e *Engine) SubmitTelegramPassword(password string) {
	e.mu.Lock()
	ch := e.passCh
	e.mu.Unlock()
	select {
	case ch <- password:
	default:
	}
}

// LogoutTelegram disconnects the MTProto client and removes the local session file.
func (e *Engine) LogoutTelegram() error {
	e.mu.Lock()
	cancel := e.tgCancel
	e.tgCancel = nil
	e.tgSrc = nil
	e.authState = "idle"
	e.authError = ""
	e.srv.SetByteSource(tg.StubSource{})
	sessPath := filepath.Join(e.cfg.DataDir, "tg_session.json")
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if err := os.Remove(sessPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SourcesJSON returns all subscribed/indexed channels with live song counts from SQLite.
func (e *Engine) SourcesJSON() string {
	e.mu.Lock()
	store := e.store
	e.mu.Unlock()
	if store == nil {
		return "[]"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sources, err := store.ListSources(ctx)
	if err != nil || len(sources) == 0 {
		return "[]"
	}
	raw, _ := json.Marshal(sources)
	return string(raw)
}

// RemoveSource deletes a subscribed channel and all its indexed tracks from SQLite.
func (e *Engine) RemoveSource(sourceKey string) error {
	e.mu.Lock()
	store := e.store
	e.mu.Unlock()
	if store == nil {
		return errors.New("database not initialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return store.DeleteSource(ctx, sourceKey)
}

// ListChannelsJSON returns all Telegram channels/groups (public & private) visible to this account.
func (e *Engine) ListChannelsJSON() (string, error) {
	e.mu.Lock()
	src := e.tgSrc
	e.mu.Unlock()
	if src == nil || !src.Ready() {
		return "[]", errors.New("telegram is not connected")
	}
	api := src.API()
	if api == nil {
		return "[]", errors.New("telegram is not connected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	channels, err := indexer.ListUserChannels(ctx, api)
	if err != nil {
		return "[]", err
	}
	raw, _ := json.Marshal(channels)
	return string(raw), nil
}

// ScanChannel resolves a @username / t.me link / numeric channel ID and indexes all audio files.
func (e *Engine) ScanChannel(channelInput string) error {
	e.mu.Lock()
	src := e.tgSrc
	store := e.store
	already := e.scanning
	e.mu.Unlock()

	if src == nil || !src.Ready() {
		return errors.New("telegram is not connected")
	}
	if already {
		return errors.New("a scan is already running")
	}

	e.mu.Lock()
	e.scanning = true
	e.scanStatus = "Resolving channel..."
	e.indexed = 0
	e.mu.Unlock()

	go func() {
		defer func() {
			e.mu.Lock()
			e.scanning = false
			e.mu.Unlock()
		}()
		ctx := context.Background()
		api := src.API()
		if api == nil {
			e.mu.Lock()
			e.scanStatus = "Error: Telegram disconnected"
			e.mu.Unlock()
			return
		}
		peer, chatID, title, err := indexer.ResolveChannel(ctx, api, src, channelInput)
		if err != nil {
			e.mu.Lock()
			e.scanStatus = "Error: " + err.Error()
			e.mu.Unlock()
			return
		}
		total, err := indexer.ScanChannelHistory(ctx, store, src, api, peer, chatID, title, func(indexed int, _ int64, status string) {
			e.mu.Lock()
			e.indexed = indexed
			e.scanStatus = status
			e.mu.Unlock()
		})
		e.mu.Lock()
		e.indexed = total
		if err != nil {
			e.scanStatus = "Scan error: " + err.Error()
		} else {
			e.scanStatus = fmt.Sprintf("Done: %d tracks from %s", total, title)
		}
		e.mu.Unlock()
	}()
	return nil
}

// AuthStateJSON returns auth + scan status for the Android UI.
func (e *Engine) AuthStateJSON() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{
		"state":       e.authState,
		"error":       e.authError,
		"scanning":    e.scanning,
		"scan_status": e.scanStatus,
		"indexed":     e.indexed,
		"api_id":      e.cfg.APIID,
		"api_hash":    e.cfg.APIHash,
	})
	return string(raw)
}

// StatusJSON returns server status, track count, Telegram state, and cache bytes as JSON.
func (e *Engine) StatusJSON() string {
	e.mu.Lock()
	srv := e.srv
	e.mu.Unlock()
	if srv == nil {
		return `{"running":false}`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	raw, _ := json.Marshal(srv.Status(ctx))
	return string(raw)
}

// BitChordManifestURL returns the ready-to-paste BitChord addon URL.
func (e *Engine) BitChordManifestURL() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return fmt.Sprintf("http://%s/music/%s/manifest.json", e.cfg.ListenAddr, e.cfg.Secret)
}

// OpenSubsonicBaseURL returns the base URL to enter in Resonada / Symfonium / Feishin.
func (e *Engine) OpenSubsonicBaseURL() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return fmt.Sprintf("http://%s", e.cfg.ListenAddr)
}

type bridgePrompt struct {
	e     *Engine
	phone string
}

func (p *bridgePrompt) Phone(context.Context) (string, error) {
	if p.phone == "" {
		return "", errors.New("phone number is required")
	}
	return p.phone, nil
}

func (p *bridgePrompt) Code(ctx context.Context) (string, error) {
	p.e.mu.Lock()
	p.e.authState = "need_code"
	ch := p.e.codeCh
	p.e.mu.Unlock()
	select {
	case c := <-ch:
		return c, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (p *bridgePrompt) Password(ctx context.Context) (string, error) {
	p.e.mu.Lock()
	p.e.authState = "need_password"
	ch := p.e.passCh
	p.e.mu.Unlock()
	select {
	case pw := <-ch:
		return pw, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
