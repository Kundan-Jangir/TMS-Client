package server

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"tms/internal/cache"
	"tms/internal/config"
	"tms/internal/db"
	"tms/internal/model"
	"tms/internal/tg"
)

const serverVersion = "0.1.0"

// Server serves OpenSubsonic + BitChord over a lightweight local HTTP server.
type Server struct {
	cfg      *config.Config
	store    *db.Store
	tgSource tg.ByteSource
	httpSrv  *http.Server
	mu       sync.Mutex
	running  bool

	headCache *cache.ByteLRU
	tailCache *cache.ByteLRU
	fastCache *cache.ByteLRU
	artCache  *cache.ByteLRU

	rateMu sync.Mutex
	fails  map[string]failRecord
}

type failRecord struct {
	count int
	until time.Time
}

// New constructs a Server using SQLite storage and bounded mobile-friendly LRU caches.
func New(cfg *config.Config, store *db.Store, src tg.ByteSource) *Server {
	if src == nil {
		src = tg.StubSource{}
	}
	budget := cfg.MaxCacheMB * 1024 * 1024
	if budget < 4*1024*1024 {
		budget = 4 * 1024 * 1024
	}
	s := &Server{
		cfg:       cfg,
		store:     store,
		tgSource:  src,
		headCache: cache.NewByteLRU(budget / 8),
		tailCache: cache.NewByteLRU(budget / 8),
		fastCache: cache.NewByteLRU(budget / 2),
		artCache:  cache.NewByteLRU(budget / 4),
		fails:     make(map[string]failRecord),
	}
	s.httpSrv = &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return s
}

// SetByteSource swaps the active Telegram streaming backend (e.g. after user logs in).
func (s *Server) SetByteSource(src tg.ByteSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if src == nil {
		src = tg.StubSource{}
	}
	s.tgSource = src
}

func (s *Server) getByteSource() tg.ByteSource {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tgSource
}

// Handler returns the root HTTP handler (useful for tests and custom listeners).
func (s *Server) Handler() http.Handler {
	return s.httpSrv.Handler
}

// Start begins listening on cfg.ListenAddr. Non-blocking if called in a goroutine.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.running = true
	s.mu.Unlock()

	err = s.httpSrv.Serve(ln)
	s.mu.Lock()
	s.running = false
	s.mu.Unlock()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Stop gracefully shuts down the HTTP server.
func (s *Server) Stop(ctx context.Context) error {
	return s.httpSrv.Shutdown(ctx)
}

// Status returns a compact runtime snapshot for CLI and Android UI.
func (s *Server) Status(ctx context.Context) map[string]any {
	count, _ := s.store.TrackCount(ctx)
	s.mu.Lock()
	running := s.running
	ready := s.tgSource.Ready()
	s.mu.Unlock()
	return map[string]any{
		"running":        running,
		"listen_addr":    s.cfg.ListenAddr,
		"version":        serverVersion,
		"track_count":    count,
		"telegram_ready": ready,
		"cache_bytes":    s.headCache.BytesUsed() + s.tailCache.BytesUsed() + s.fastCache.BytesUsed() + s.artCache.BytesUsed(),
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)

	// OpenSubsonic / Subsonic REST (with or without /{secret} prefix)
	mux.HandleFunc("/rest/", s.handleSubsonic)
	mux.HandleFunc("/music/rest/", s.handleSubsonic)

	// BitChord Addon routes
	mux.HandleFunc("/music/", s.handleMusicRoute)

	return s.withCORS(mux)
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Range, Authorization, Content-Type, Accept, Origin")
		h.Set("Access-Control-Expose-Headers", "Content-Range, Content-Length, Accept-Ranges, Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Status(r.Context()))
}

func (s *Server) checkSecret(raw string) bool {
	if s.cfg.Secret == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(raw), []byte(s.cfg.Secret)) == 1
}

func (s *Server) isRateLimited(r *http.Request) bool {
	ip := clientIP(r)
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	rec, ok := s.fails[ip]
	return ok && time.Now().Before(rec.until)
}

func (s *Server) noteAuth(r *http.Request, ok bool) {
	ip := clientIP(r)
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if ok {
		delete(s.fails, ip)
		return
	}
	rec := s.fails[ip]
	rec.count++
	if rec.count >= 10 {
		rec.until = time.Now().Add(60 * time.Second)
		rec.count = 0
	}
	s.fails[ip] = rec
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if ip, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(ip)
		}
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) baseURL(r *http.Request, prefix string) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s%s", scheme, r.Host, prefix)
}

func (s *Server) streamTrack(w http.ResponseWriter, r *http.Request, trackID string) {
	t, err := s.store.GetTrack(r.Context(), trackID)
	if err != nil {
		http.Error(w, "database error", http.StatusInternalServerError)
		return
	}
	if t == nil {
		http.Error(w, "track not found", http.StatusNotFound)
		return
	}
	total := t.SizeBytes
	if total <= 0 {
		http.Error(w, "empty audio file", http.StatusInternalServerError)
		return
	}

	start, end, isRange, ok := parseRange(r.Header.Get("Range"), total)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	need := end - start + 1
	etag := fmt.Sprintf(`"%s-%d"`, t.ID, total)
	if !isRange && r.Header.Get("If-None-Match") == etag {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	ct := t.MimeType
	if t.IsAtmos {
		ct = "audio/mp4"
	} else if ct == "" {
		ct = "audio/flac"
	}
	largeDeflate := t.ZipMethod == 8 && total > 8*1024*1024
	acceptRanges := "bytes"
	if largeDeflate {
		acceptRanges = "none"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Accept-Ranges", acceptRanges)
	w.Header().Set("Content-Length", strconv.FormatInt(need, 10))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
	if isRange {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	status := http.StatusOK
	if isRange {
		status = http.StatusPartialContent
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}

	// 1. Instant RAM cache hits (head tag probe, tail moov/APEv2 probe, fast-start prefix).
	if head, found := s.headCache.Get(t.ID); found && start+need <= int64(len(head)) {
		w.WriteHeader(status)
		_, _ = w.Write(head[start : start+need])
		return
	}
	if tail, found := s.tailCache.Get(t.ID); found {
		tailStart := total - int64(len(tail))
		if start >= tailStart && start+need <= total {
			rel := start - tailStart
			w.WriteHeader(status)
			_, _ = w.Write(tail[rel : rel+need])
			return
		}
	}
	if pre, found := s.fastCache.Get(t.ID); found && start+need <= int64(len(pre)) {
		w.WriteHeader(status)
		_, _ = w.Write(pre[start : start+need])
		return
	}

	// 2. Pull from MTProto ByteSource.
	src := s.getByteSource()
	if !src.Ready() {
		http.Error(w, "telegram not connected", http.StatusServiceUnavailable)
		return
	}

	if t.ZipMethod == 8 && t.ZipCompSize > 0 {
		s.streamDeflateZip(w, r, src, t, start, need, status)
		return
	}

	rc, err := src.OpenRange(r.Context(), t, t.ZipDataOffset+start, need)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer rc.Close()

	w.WriteHeader(status)
	var capture *bytes.Buffer
	captureLimit := 0
	if start == 0 && s.cfg.FastStartBytes > 0 {
		captureLimit = s.cfg.FastStartBytes
		capture = &bytes.Buffer{}
	} else if start >= max(0, total-int64(s.cfg.TailCacheBytes)) && need <= int64(s.cfg.TailCacheBytes) {
		captureLimit = int(need)
		capture = &bytes.Buffer{}
	}

	buf := make([]byte, 64*1024)
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if capture != nil && capture.Len() < captureLimit {
				rem := captureLimit - capture.Len()
				if rem > len(chunk) {
					rem = len(chunk)
				}
				capture.Write(chunk[:rem])
			}
			if _, werr := w.Write(chunk); werr != nil {
				return
			}
		}
		if rerr != nil {
			break
		}
	}

	if capture != nil && capture.Len() > 0 {
		data := capture.Bytes()
		if start == 0 {
			s.fastCache.Set(t.ID, data)
			headLen := min(len(data), s.cfg.HeadCacheBytes)
			s.headCache.Set(t.ID, append([]byte(nil), data[:headLen]...))
		} else if int64(len(data)) == need {
			s.tailCache.Set(t.ID, data)
		}
	}
}

func (s *Server) streamDeflateZip(w http.ResponseWriter, r *http.Request, src tg.ByteSource, t *model.Track, start, need int64, status int) {
	rc, err := src.OpenRange(r.Context(), t, t.ZipDataOffset, t.ZipCompSize)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer rc.Close()

	fr := flate.NewReader(rc)
	defer fr.Close()

	if start > 0 {
		if _, err := io.CopyN(io.Discard, fr, start); err != nil {
			http.Error(w, "failed to seek deflate stream", http.StatusBadGateway)
			return
		}
	}
	w.WriteHeader(status)
	_, _ = io.CopyN(w, fr, need)
}

func parseRange(hdr string, total int64) (start, end int64, isRange, ok bool) {
	if hdr == "" {
		return 0, total - 1, false, true
	}
	if !strings.HasPrefix(hdr, "bytes=") {
		return 0, total - 1, false, true
	}
	spec := strings.TrimPrefix(hdr, "bytes=")
	if comma := strings.IndexByte(spec, ','); comma >= 0 {
		spec = spec[:comma]
	}
	first, last, hasDash := strings.Cut(strings.TrimSpace(spec), "-")
	if !hasDash {
		return 0, 0, true, false
	}
	if first == "" && last != "" {
		suffix, err := strconv.ParseInt(last, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, true, false
		}
		start = max(0, total-suffix)
		end = total - 1
		return start, end, true, true
	}
	sVal, err := strconv.ParseInt(first, 10, 64)
	if err != nil || sVal < 0 || sVal >= total {
		return 0, 0, true, false
	}
	eVal := total - 1
	if last != "" {
		parsed, err := strconv.ParseInt(last, 10, 64)
		if err != nil || parsed < sVal {
			return 0, 0, true, false
		}
		if parsed < eVal {
			eVal = parsed
		}
	}
	return sVal, eVal, true, true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
