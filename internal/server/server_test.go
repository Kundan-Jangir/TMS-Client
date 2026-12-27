package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"tms/internal/cache"
	"tms/internal/config"
	"tms/internal/db"
	"tms/internal/model"
	"tms/internal/server"
	"tms/internal/sniffer"
)

type memSource struct {
	data map[string][]byte
}

func (m memSource) Ready() bool { return true }

func (m memSource) OpenRange(_ context.Context, t *model.Track, start, length int64) (io.ReadCloser, error) {
	b := m.data[t.ID]
	end := start + length
	if end > int64(len(b)) {
		end = int64(len(b))
	}
	return io.NopCloser(bytes.NewReader(b[start:end])), nil
}

func (m memSource) Artwork(context.Context, *model.Track) ([]byte, string, error) {
	return []byte{0xFF, 0xD8, 0xFF, 0xD9}, "image/jpeg", nil
}

func TestByteLRU(t *testing.T) {
	c := cache.NewByteLRU(64 * 1024)
	a := make([]byte, 40*1024)
	b := make([]byte, 40*1024)
	c.Set("a", a)
	c.Set("b", b)
	if _, ok := c.Get("a"); ok {
		t.Fatal("expected key a to be evicted")
	}
	if got, ok := c.Get("b"); !ok || len(got) != len(b) {
		t.Fatal("expected key b to remain cached")
	}
}

func TestSnifferFallback(t *testing.T) {
	m := sniffer.ParseHeader([]byte("xxxx"), "Daft Punk - Instant Crush.flac")
	if m.Artist != "Daft Punk" || m.Title != "Instant Crush" || m.Format != "flac" {
		t.Fatalf("unexpected meta: %+v", m)
	}
}

func TestEndToEndSubsonicAndBitChord(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default(dir)
	cfg.DBPath = filepath.Join(dir, "test.db")
	cfg.Secret = "testsecret"
	cfg.Username = "u"
	cfg.Password = "p"

	store, err := db.Open(cfg.DBPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	payload := bytes.Repeat([]byte("ABCDEFGH"), 128) // 1024 bytes
	track := model.Track{
		ID:         "-1001_42",
		SourceKey:  "-1001",
		ChatID:     -1001,
		MsgID:      42,
		FileName:   "Starboy.flac",
		Title:      "Starboy",
		Artist:     "The Weeknd",
		Album:      "Starboy",
		Duration:   230,
		SizeBytes:  int64(len(payload)),
		Format:     "flac",
		MimeType:   "audio/flac",
		SampleRate: 96000,
		BitDepth:   24,
		BitRate:    2800,
		ISRC:       "USUG11600976",
		Quality:    "FLAC 24-bit/96.0kHz",
		HasArtwork: true,
	}
	if err := store.UpsertTrack(context.Background(), track); err != nil {
		t.Fatalf("upsert track: %v", err)
	}

	srv := server.New(cfg, store, memSource{data: map[string][]byte{track.ID: payload}})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. OpenSubsonic ping + auth
	resp, err := http.Get(ts.URL + "/rest/ping.view?f=json&u=u&p=p")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("subsonic ping failed: err=%v resp=%v", err, resp)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(body, []byte(`"status":"ok"`)) || !bytes.Contains(body, []byte(`"openSubsonic":true`)) {
		t.Fatalf("unexpected ping body: %s", body)
	}

	// 2. OpenSubsonic FTS5 search3
	resp, err = http.Get(ts.URL + "/rest/search3.view?f=json&u=u&p=p&query=Star")
	if err != nil {
		t.Fatalf("search3 error: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(body, []byte(`"title":"Starboy"`)) {
		t.Fatalf("search3 missing Starboy: %s", body)
	}

	// 3. BitChord manifest
	resp, err = http.Get(ts.URL + "/music/testsecret/manifest.json")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("manifest failed: err=%v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(body, []byte(`"canServeLossless":true`)) {
		t.Fatalf("unexpected manifest: %s", body)
	}

	// 4. BitChord ISRC lookup
	resp, err = http.Get(ts.URL + "/music/testsecret/isrc/USUG11600976")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("isrc failed: err=%v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(body, []byte(`"tier":"HI_RES"`)) {
		t.Fatalf("unexpected isrc body: %s", body)
	}

	// 5. HTTP 206 byte-range audio streaming
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/music/testsecret/audio/"+track.ID, nil)
	req.Header.Set("Range", "bytes=0-15")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("range request failed: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(body) != 16 || !bytes.Equal(body, payload[:16]) {
		t.Fatalf("unexpected 206 response: status=%d len=%d body=%q", resp.StatusCode, len(body), body)
	}

	// 6. Status sanity check
	raw, _ := json.Marshal(srv.Status(context.Background()))
	if !bytes.Contains(raw, []byte(`"track_count":1`)) {
		t.Fatalf("unexpected status: %s", string(raw))
	}
}
