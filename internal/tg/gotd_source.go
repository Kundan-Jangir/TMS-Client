package tg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"

	"tms/internal/model"
	"tms/internal/sniffer"
)

// AuthPrompt supplies phone number, OTP code, and optional 2FA password.
// Desktop CLI reads from stdin; Android UI resolves these from Compose dialogs.
type AuthPrompt interface {
	Phone(ctx context.Context) (string, error)
	Code(ctx context.Context) (string, error)
	Password(ctx context.Context) (string, error)
}

type cachedLoc struct {
	loc      *tg.InputDocumentFileLocation
	size     int64
	dcID     int
	fileName string
	mimeType string
}

type cachedChannel struct {
	channelID  int64
	accessHash int64
}

// ChannelMessageHandler is invoked when a new message arrives in a channel.
type ChannelMessageHandler func(ctx context.Context, chatID, msgID int64, doc *tg.Document)

// GotdSource implements ByteSource on top of gotd/td with a DC-aware file location cache
// and aligned upload.getFile byte-range streaming (single files & split parts).
type GotdSource struct {
	apiID       int
	apiHash     string
	sessionPath string
	client      *telegram.Client
	dispatcher  tg.UpdateDispatcher

	mu        sync.RWMutex
	ready     bool
	api       *tg.Client
	locs      map[string]cachedLoc
	channels  map[int64]cachedChannel
	onNewDoc  ChannelMessageHandler
}

// NewGotdSource creates a gotd/td-backed Telegram streaming engine storing its session in dataDir.
func NewGotdSource(apiID int, apiHash, dataDir string) (*GotdSource, error) {
	if apiID <= 0 || apiHash == "" {
		return nil, errors.New("api_id and api_hash are required")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	sessPath := filepath.Join(dataDir, "tg_session.json")
	disp := tg.NewUpdateDispatcher()
	s := &GotdSource{
		apiID:       apiID,
		apiHash:     apiHash,
		sessionPath: sessPath,
		dispatcher:  disp,
		locs:        make(map[string]cachedLoc),
		channels:    make(map[int64]cachedChannel),
	}
	disp.OnNewChannelMessage(func(ctx context.Context, _ tg.Entities, u *tg.UpdateNewChannelMessage) error {
		m, ok := u.Message.(*tg.Message)
		if !ok {
			return nil
		}
		media, ok := m.Media.(*tg.MessageMediaDocument)
		if !ok {
			return nil
		}
		doc, ok := media.Document.(*tg.Document)
		if !ok {
			return nil
		}
		pc, ok := m.PeerID.(*tg.PeerChannel)
		if !ok {
			return nil
		}
		chatID := -1000000000000 - pc.ChannelID
		s.mu.RLock()
		_, monitored := s.channels[chatID]
		handler := s.onNewDoc
		s.mu.RUnlock()
		if monitored && handler != nil {
			go handler(context.Background(), chatID, int64(m.ID), doc)
		}
		return nil
	})
	s.client = telegram.NewClient(apiID, apiHash, telegram.Options{
		SessionStorage: &session.FileStorage{Path: sessPath},
		UpdateHandler:  disp,
	})
	return s, nil
}

// SetNewMessageHandler registers a callback invoked for new documents in monitored channels.
func (s *GotdSource) SetNewMessageHandler(h ChannelMessageHandler) {
	s.mu.Lock()
	s.onNewDoc = h
	s.mu.Unlock()
}

// CacheChannelPeer stores a channel's ID and access_hash so file_reference refreshes work for channels.
func (s *GotdSource) CacheChannelPeer(chatID, channelID, accessHash int64) {
	s.mu.Lock()
	s.channels[chatID] = cachedChannel{channelID: channelID, accessHash: accessHash}
	s.mu.Unlock()
}

// SessionPath returns the session JSON file path.
func (s *GotdSource) SessionPath() string {
	return s.sessionPath
}

// Run starts the MTProto connection, authenticates if needed, and blocks until ctx is canceled.
func (s *GotdSource) Run(ctx context.Context, prompt AuthPrompt, onReady func(api *tg.Client) error) error {
	return s.client.Run(ctx, func(ctx context.Context) error {
		status, err := s.client.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !status.Authorized {
			if prompt == nil {
				return errors.New("telegram session not authorized and no AuthPrompt provided")
			}
			flow := auth.NewFlow(promptAuthAdapter{p: prompt}, auth.SendCodeOptions{})
			if err := s.client.Auth().IfNecessary(ctx, flow); err != nil {
				return err
			}
		}

		api := s.client.API()
		s.mu.Lock()
		s.api = api
		s.ready = true
		s.mu.Unlock()

		defer func() {
			s.mu.Lock()
			s.ready = false
			s.api = nil
			s.mu.Unlock()
		}()

		if onReady != nil {
			if err := onReady(api); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	})
}

// API returns the active *tg.Client if connected.
func (s *GotdSource) API() *tg.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.api
}

// Ready reports whether the MTProto session is authorized and active.
func (s *GotdSource) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ready && s.api != nil
}

// CacheLocation stores a resolved InputDocumentFileLocation so streaming skips extra RPC lookups.
func (s *GotdSource) CacheLocation(chatID, msgID int64, doc *tg.Document, fileName string) {
	if doc == nil {
		return
	}
	key := locKey(chatID, msgID)
	s.mu.Lock()
	s.locs[key] = cachedLoc{
		loc: &tg.InputDocumentFileLocation{
			ID:            doc.ID,
			AccessHash:    doc.AccessHash,
			FileReference: doc.FileReference,
		},
		size:     doc.Size,
		dcID:     doc.DCID,
		fileName: fileName,
		mimeType: doc.MimeType,
	}
	s.mu.Unlock()
}

// OpenRange streams [start, start+length) bytes of t, automatically handling split parts.
func (s *GotdSource) OpenRange(ctx context.Context, t *model.Track, start, length int64) (io.ReadCloser, error) {
	if !s.Ready() {
		return nil, ErrNotConnected
	}
	parts := t.Parts
	if len(parts) == 0 {
		parts = []model.SplitPart{{
			MsgID: t.MsgID,
			Start: 0,
			End:   t.SizeBytes + t.ZipDataOffset,
			Size:  t.SizeBytes + t.ZipDataOffset,
		}}
	}
	return &splitRangeReader{
		ctx:    ctx,
		src:    s,
		chatID: t.ChatID,
		parts:  parts,
		pos:    start,
		end:    start + length,
	}, nil
}

// Artwork fetches embedded FLAC/ID3v2 cover art from the first 512 KB of the track.
func (s *GotdSource) Artwork(ctx context.Context, t *model.Track) ([]byte, string, error) {
	if !s.Ready() {
		return nil, "", ErrNotConnected
	}
	if !t.HasArtwork {
		return nil, "", errors.New("track has no embedded artwork")
	}
	probeLen := min(t.SizeBytes, int64(512*1024))
	if probeLen <= 0 {
		return nil, "", errors.New("empty track")
	}
	rc, err := s.OpenRange(ctx, t, t.ZipDataOffset, probeLen)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	buf, err := io.ReadAll(rc)
	if err != nil {
		return nil, "", err
	}
	img, mime := sniffer.ExtractArtwork(buf)
	if len(img) == 0 {
		return nil, "", errors.New("artwork block not found in header")
	}
	return img, mime, nil
}

func (s *GotdSource) resolveLocation(ctx context.Context, chatID, msgID int64, force bool) (cachedLoc, error) {
	key := locKey(chatID, msgID)
	if !force {
		s.mu.RLock()
		cl, ok := s.locs[key]
		s.mu.RUnlock()
		if ok {
			return cl, nil
		}
	}

	api := s.API()
	if api == nil {
		return cachedLoc{}, ErrNotConnected
	}

	// Use channels.getMessages when we have a cached channel peer; otherwise fallback to messages.getMessages.
	s.mu.RLock()
	chPeer, isChannel := s.channels[chatID]
	s.mu.RUnlock()

	var res tg.MessagesMessagesClass
	var err error
	inputMsgs := []tg.InputMessageClass{&tg.InputMessageID{ID: int(msgID)}}
	if isChannel {
		res, err = api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: chPeer.channelID, AccessHash: chPeer.accessHash},
			ID:      inputMsgs,
		})
	} else {
		res, err = api.MessagesGetMessages(ctx, inputMsgs)
	}
	if err != nil {
		return cachedLoc{}, err
	}
	var msgs []tg.MessageClass
	switch v := res.(type) {
	case *tg.MessagesMessages:
		msgs = v.Messages
	case *tg.MessagesMessagesSlice:
		msgs = v.Messages
	case *tg.MessagesChannelMessages:
		msgs = v.Messages
	}
	for _, mc := range msgs {
		m, ok := mc.(*tg.Message)
		if !ok || m.ID != int(msgID) {
			continue
		}
		media, ok := m.Media.(*tg.MessageMediaDocument)
		if !ok {
			continue
		}
		doc, ok := media.Document.(*tg.Document)
		if !ok {
			continue
		}
		s.CacheLocation(chatID, msgID, doc, "")
		s.mu.RLock()
		cl := s.locs[key]
		s.mu.RUnlock()
		return cl, nil
	}
	return cachedLoc{}, fmt.Errorf("document not found for chat=%d msg=%d", chatID, msgID)
}

const (
	tgAlign = int64(4096)
	tgChunk = int64(512 * 1024) // 512 KB aligned chunks: fast & low RAM on Android
)

type splitRangeReader struct {
	ctx    context.Context
	src    *GotdSource
	chatID int64
	parts  []model.SplitPart
	pos    int64
	end    int64
	buf    []byte
	bufOff int
}

func (r *splitRangeReader) Read(p []byte) (int, error) {
	if r.bufOff < len(r.buf) {
		n := copy(p, r.buf[r.bufOff:])
		r.bufOff += n
		return n, nil
	}
	if r.pos >= r.end {
		return 0, io.EOF
	}
	if err := r.fill(); err != nil {
		return 0, err
	}
	n := copy(p, r.buf[r.bufOff:])
	r.bufOff += n
	return n, nil
}

func (r *splitRangeReader) Close() error {
	r.buf = nil
	return nil
}

func (r *splitRangeReader) fill() error {
	var target *model.SplitPart
	for i := range r.parts {
		if r.pos >= r.parts[i].Start && r.pos < r.parts[i].End {
			target = &r.parts[i]
			break
		}
	}
	if target == nil {
		return io.EOF
	}

	partOffset := r.pos - target.Start
	alignedOff := (partOffset / tgAlign) * tgAlign
	skip := int(partOffset - alignedOff)

	cl, err := r.src.resolveLocation(r.ctx, r.chatID, target.MsgID, false)
	if err != nil {
		return err
	}
	api := r.src.API()
	if api == nil {
		return ErrNotConnected
	}

	resp, err := api.UploadGetFile(r.ctx, &tg.UploadGetFileRequest{
		Location: cl.loc,
		Offset:   alignedOff,
		Limit:    int(tgChunk),
	})
	if err != nil {
		// Retry once after refreshing file_reference on expiration.
		cl, rerr := r.src.resolveLocation(r.ctx, r.chatID, target.MsgID, true)
		if rerr != nil {
			return err
		}
		resp, err = api.UploadGetFile(r.ctx, &tg.UploadGetFileRequest{
			Location: cl.loc,
			Offset:   alignedOff,
			Limit:    int(tgChunk),
		})
		if err != nil {
			return err
		}
	}
	fileResp, ok := resp.(*tg.UploadFile)
	if !ok || len(fileResp.Bytes) <= skip {
		return io.EOF
	}

	data := fileResp.Bytes[skip:]
	maxNeed := r.end - r.pos
	if int64(len(data)) > maxNeed {
		data = data[:maxNeed]
	}
	r.buf = data
	r.bufOff = 0
	r.pos += int64(len(data))
	return nil
}

func locKey(chatID, msgID int64) string {
	return fmt.Sprintf("%d:%d", chatID, msgID)
}

type promptAuthAdapter struct {
	p AuthPrompt
}

func (a promptAuthAdapter) Phone(ctx context.Context) (string, error) { return a.p.Phone(ctx) }
func (a promptAuthAdapter) Password(ctx context.Context) (string, error) {
	return a.p.Password(ctx)
}
func (a promptAuthAdapter) Code(ctx context.Context, _ *tg.AuthSentCode) (string, error) {
	return a.p.Code(ctx)
}
func (a promptAuthAdapter) AcceptTermsOfService(context.Context, tg.HelpTermsOfService) error {
	return nil
}
func (a promptAuthAdapter) SignUp(context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("sign up is not supported")
}
