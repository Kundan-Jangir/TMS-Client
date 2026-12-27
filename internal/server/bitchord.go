package server

import (
	"fmt"
	"net/http"
	"strings"

	"tms/internal/model"
)

// Minimal 1x1 dark PNG fallback icon so /icon.png always returns 200 without bundling assets.
var fallbackIconPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde, 0x00, 0x00, 0x00,
	0x0c, 0x49, 0x44, 0x41, 0x54, 0x08, 0xd7, 0x63, 0x20, 0x30, 0x60, 0x00,
	0x00, 0x00, 0x6a, 0x00, 0x1b, 0x8e, 0x4f, 0x9a, 0x3b, 0x00, 0x00, 0x00,
	0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

// handleMusicRoute dispatches /music/{secret}/<action>[/<arg>] for BitChord.
func (s *Server) handleMusicRoute(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/music/")
	secret, rest, ok := strings.Cut(trimmed, "/")
	if !ok || !s.checkSecret(secret) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	base := s.baseURL(r, "/music/"+secret)
	action, arg, _ := strings.Cut(rest, "/")
	ctx := r.Context()

	switch action {
	case "manifest.json":
		count, _ := s.store.TrackCount(ctx)
		w.Header().Set("Cache-Control", "public, max-age=600")
		writeJSON(w, http.StatusOK, map[string]any{
			"id":                  "com.tms.telegrammusic",
			"name":                s.cfg.ServerName,
			"version":             fmt.Sprintf("%s • %d songs", serverVersion, count),
			"description":         "Fast on-device Telegram lossless & Dolby Atmos music server",
			"icon":                base + "/icon.png",
			"canServeLossless":    true,
			"canServeDolbyAtmos":  true,
			"resources":           []string{"search", "stream", "isrc"},
			"types":               []string{"track"},
			"contentType":         "music",
			"endpoints": map[string]string{
				"search": base + "/search?q={query}",
				"isrc":   base + "/isrc/{isrc}",
				"stream": base + "/stream/{id}",
				"audio":  base + "/audio/{id}",
			},
		})

	case "icon.png":
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fallbackIconPNG)

	case "search":
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		tracks, _ := s.store.Search(ctx, q, 60, 0)
		items := make([]map[string]any, 0, len(tracks))
		for i := range tracks {
			items = append(items, formatBitChordTrack(&tracks[i], base))
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"tracks": items})

	case "isrc", "resolve-isrc":
		code := arg
		if code == "" {
			code = r.URL.Query().Get("code")
		}
		if code == "" {
			code = r.URL.Query().Get("isrc")
		}
		code = strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(code), ".json"))
		if code == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ISRC required", "tracks": []any{}})
			return
		}
		matches, _ := s.store.FindByISRC(ctx, code)
		if action == "resolve-isrc" {
			if len(matches) == 0 {
				writeJSON(w, http.StatusNotFound, map[string]any{"error": "Track not found", "trackId": nil})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"trackId": matches[0].ID, "id": matches[0].ID})
			return
		}
		items := make([]map[string]any, 0, len(matches))
		for i := range matches {
			items = append(items, formatBitChordTrack(&matches[i], base))
		}
		writeJSON(w, http.StatusOK, map[string]any{"tracks": items})

	case "stream":
		t, err := s.store.GetTrack(ctx, arg)
		if err != nil || t == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Track not found"})
			return
		}
		fmtOut := t.Format
		container := fmtOut
		mode := "STEREO"
		if t.IsAtmos {
			fmtOut = "eac3-joc"
			container = "mp4"
			mode = "DOLBY_ATMOS"
		}
		tier := t.Tier()
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"url":           base + "/audio/" + t.ID,
			"format":        fmtOut,
			"codec":         fmtOut,
			"container":     container,
			"manifest":      "none",
			"encrypted":     false,
			"audioMode":     mode,
			"sampleRate":    t.SampleRate,
			"bitDepth":      t.BitDepth,
			"quality":       tier,
			"audioQuality":  tier,
			"tier":          tier,
			"streamQuality": t.Quality,
			"description":   t.Quality,
		})

	case "audio":
		s.streamTrack(w, r, arg)

	case "artwork":
		s.serveArtwork(w, r, arg)

	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
	}
}

func (s *Server) serveArtwork(w http.ResponseWriter, r *http.Request, id string) {
	if cached, ok := s.artCache.Get(id); ok {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(cached)
		return
	}
	t, err := s.store.GetTrack(r.Context(), id)
	if err == nil && t != nil {
		if raw, ct, err := s.getByteSource().Artwork(r.Context(), t); err == nil && len(raw) > 0 {
			s.artCache.Set(id, raw)
			if ct == "" {
				ct = "image/jpeg"
			}
			w.Header().Set("Content-Type", ct)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return
		}
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(fallbackIconPNG)
}

func formatBitChordTrack(t *model.Track, base string) map[string]any {
	tier := t.Tier()
	return map[string]any{
		"id":           t.ID,
		"title":        t.Title,
		"artist":       t.Artist,
		"album":        t.Album,
		"duration":     t.Duration,
		"isrc":         t.ISRC,
		"format":       t.Format,
		"quality":      t.Quality,
		"tier":         tier,
		"audioQuality": tier,
		"sampleRate":   t.SampleRate,
		"bitDepth":     t.BitDepth,
		"sizeBytes":    t.SizeBytes,
		"isAtmos":      t.IsAtmos,
		"artwork":      base + "/artwork/" + t.ID,
		"streamUrl":    base + "/audio/" + t.ID,
	}
}
