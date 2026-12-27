package server

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"tms/internal/model"
)

func (s *Server) handleSubsonic(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	endpoint := strings.TrimPrefix(r.URL.Path, "/music/rest/")
	if endpoint == r.URL.Path {
		endpoint = strings.TrimPrefix(r.URL.Path, "/rest/")
	}
	endpoint = strings.TrimSuffix(strings.TrimSpace(endpoint), ".view")
	endpoint = strings.Trim(endpoint, "/")

	if s.isRateLimited(r) {
		s.writeSubsonicError(w, r, 40, "Too many failed attempts. Wait 60s.")
		return
	}
	if !s.checkSubsonicAuth(r) {
		s.noteAuth(r, false)
		s.writeSubsonicError(w, r, 40, "Wrong username or password")
		return
	}
	s.noteAuth(r, true)

	ctx := r.Context()
	switch endpoint {
	case "ping":
		s.writeSubsonicOK(w, r, nil)
	case "getLicense":
		s.writeSubsonicOK(w, r, map[string]any{"license": map[string]any{"valid": true}})
	case "getOpenSubsonicExtensions":
		s.writeSubsonicOK(w, r, map[string]any{
			"openSubsonicExtensions": []map[string]any{
				{"name": "apiKeyAuthentication", "versions": []int{1}},
			},
		})
	case "getMusicFolders":
		sources, _ := s.store.ListSources(ctx)
		folders := make([]map[string]any, 0, len(sources))
		for i, src := range sources {
			folders = append(folders, map[string]any{"id": i + 1, "name": src.Title})
		}
		if len(folders) == 0 {
			folders = append(folders, map[string]any{"id": 1, "name": s.cfg.ServerName})
		}
		s.writeSubsonicOK(w, r, map[string]any{"musicFolders": map[string]any{"musicFolder": folders}})

	case "stream", "download":
		s.streamTrack(w, r, r.FormValue("id"))

	case "getCoverArt":
		s.serveArtwork(w, r, r.FormValue("id"))

	case "getSong":
		t, err := s.store.GetTrack(ctx, r.FormValue("id"))
		if err != nil || t == nil {
			s.writeSubsonicError(w, r, 70, "Song not found")
			return
		}
		s.writeSubsonicOK(w, r, map[string]any{"song": subsonicSong(t)})

	case "search3", "search2":
		q := strings.Trim(r.FormValue("query"), `" `)
		limit := parseIntDefault(r.FormValue("songCount"), 50)
		offset := parseIntDefault(r.FormValue("songOffset"), 0)
		tracks, _ := s.store.Search(ctx, q, limit, offset)
		songs := make([]map[string]any, 0, len(tracks))
		for i := range tracks {
			songs = append(songs, subsonicSong(&tracks[i]))
		}
		key := "searchResult3"
		if endpoint == "search2" {
			key = "searchResult2"
		}
		s.writeSubsonicOK(w, r, map[string]any{
			key: map[string]any{"artist": []any{}, "album": []any{}, "song": songs},
		})

	case "getRandomSongs":
		size := parseIntDefault(r.FormValue("size"), 25)
		tracks, _ := s.store.RandomTracks(ctx, size)
		songs := make([]map[string]any, 0, len(tracks))
		for i := range tracks {
			songs = append(songs, subsonicSong(&tracks[i]))
		}
		s.writeSubsonicOK(w, r, map[string]any{"randomSongs": map[string]any{"song": songs}})

	case "getArtists":
		artists, _ := s.store.ListArtists(ctx)
		grouped := make(map[string][]map[string]any)
		var letters []string
		for _, a := range artists {
			ch := "#"
			if a.Name != "" {
				first := strings.ToUpper(a.Name[:1])
				if first[0] >= 'A' && first[0] <= 'Z' {
					ch = first
				}
			}
			if _, exists := grouped[ch]; !exists {
				letters = append(letters, ch)
			}
			grouped[ch] = append(grouped[ch], map[string]any{
				"id":         a.ID,
				"name":       a.Name,
				"albumCount": a.AlbumCount,
				"coverArt":   a.CoverArt,
			})
		}
		indexes := make([]map[string]any, 0, len(letters))
		for _, l := range letters {
			indexes = append(indexes, map[string]any{"name": l, "artist": grouped[l]})
		}
		s.writeSubsonicOK(w, r, map[string]any{
			"artists": map[string]any{
				"ignoredArticles": "The El La Los Las Le Les",
				"index":           indexes,
			},
		})

	case "getArtist":
		id := r.FormValue("id")
		artists, _ := s.store.ListArtists(ctx)
		var target *model.ArtistSummary
		for i := range artists {
			if artists[i].ID == id {
				target = &artists[i]
				break
			}
		}
		if target == nil {
			s.writeSubsonicError(w, r, 70, "Artist not found")
			return
		}
		allAlbums, _ := s.store.ListAlbums(ctx, 500, 0, "")
		var albs []map[string]any
		for _, a := range allAlbums {
			if a.ArtistID == target.ID {
				albs = append(albs, map[string]any{
					"id":        a.ID,
					"name":      a.Name,
					"artist":    a.Artist,
					"artistId":  a.ArtistID,
					"songCount": a.SongCount,
					"duration":  a.Duration,
					"year":      a.Year,
					"coverArt":  a.CoverArt,
				})
			}
		}
		s.writeSubsonicOK(w, r, map[string]any{
			"artist": map[string]any{
				"id":         target.ID,
				"name":       target.Name,
				"albumCount": len(albs),
				"album":      albs,
			},
		})

	case "getAlbumList2", "getAlbumList":
		size := parseIntDefault(r.FormValue("size"), 40)
		offset := parseIntDefault(r.FormValue("offset"), 0)
		order := strings.ToLower(r.FormValue("type"))
		albs, _ := s.store.ListAlbums(ctx, size, offset, order)
		items := make([]map[string]any, 0, len(albs))
		for _, a := range albs {
			items = append(items, map[string]any{
				"id":        a.ID,
				"name":      a.Name,
				"artist":    a.Artist,
				"artistId":  a.ArtistID,
				"songCount": a.SongCount,
				"duration":  a.Duration,
				"year":      a.Year,
				"coverArt":  a.CoverArt,
			})
		}
		key := "albumList2"
		if endpoint == "getAlbumList" {
			key = "albumList"
		}
		s.writeSubsonicOK(w, r, map[string]any{key: map[string]any{"album": items}})

	case "getAlbum":
		id := r.FormValue("id")
		tracks, _ := s.store.TracksByAlbumID(ctx, id)
		if len(tracks) == 0 {
			s.writeSubsonicError(w, r, 70, "Album not found")
			return
		}
		songs := make([]map[string]any, 0, len(tracks))
		dur := 0
		cover := ""
		for i := range tracks {
			songs = append(songs, subsonicSong(&tracks[i]))
			dur += tracks[i].Duration
			if cover == "" && tracks[i].HasArtwork {
				cover = tracks[i].ID
			}
		}
		albName := tracks[0].Album
		if albName == "" {
			albName = "Singles"
		}
		artName := tracks[0].Artist
		if artName == "" {
			artName = "Unknown Artist"
		}
		s.writeSubsonicOK(w, r, map[string]any{
			"album": map[string]any{
				"id":        id,
				"name":      albName,
				"artist":    artName,
				"artistId":  model.MakeEntityID("art", artName),
				"songCount": len(songs),
				"duration":  dur,
				"coverArt":  cover,
				"song":      songs,
			},
		})

	case "getScanStatus":
		count, _ := s.store.TrackCount(ctx)
		s.writeSubsonicOK(w, r, map[string]any{
			"scanStatus": map[string]any{"scanning": false, "count": count},
		})

	case "getIndexes":
		artists, _ := s.store.ListArtists(ctx)
		items := make([]map[string]any, 0, len(artists))
		for _, a := range artists {
			items = append(items, map[string]any{"id": a.ID, "name": a.Name})
		}
		s.writeSubsonicOK(w, r, map[string]any{
			"indexes": map[string]any{
				"lastModified": time.Now().UnixMilli(),
				"index":        []map[string]any{{"name": "#", "artist": items}},
			},
		})

	default:
		s.writeSubsonicOK(w, r, nil)
	}
}

func (s *Server) checkSubsonicAuth(r *http.Request) bool {
	u := strings.TrimSpace(r.FormValue("u"))
	if s.cfg.Username == "" && s.cfg.Password == "" {
		return true
	}
	if subtle.ConstantTimeCompare([]byte(u), []byte(s.cfg.Username)) != 1 {
		return false
	}
	if p := r.FormValue("p"); p != "" {
		if strings.HasPrefix(p, "enc:") {
			if decoded, err := hex.DecodeString(strings.TrimPrefix(p, "enc:")); err == nil {
				p = string(decoded)
			}
		}
		return subtle.ConstantTimeCompare([]byte(p), []byte(s.cfg.Password)) == 1
	}
	if tok, salt := r.FormValue("t"), r.FormValue("s"); tok != "" && salt != "" {
		sum := md5.Sum([]byte(s.cfg.Password + salt))
		expected := hex.EncodeToString(sum[:])
		return subtle.ConstantTimeCompare([]byte(strings.ToLower(tok)), []byte(expected)) == 1
	}
	return false
}

func subsonicSong(t *model.Track) map[string]any {
	alb := t.Album
	if alb == "" {
		alb = "Singles"
	}
	art := t.Artist
	if art == "" {
		art = "Unknown Artist"
	}
	ct := t.MimeType
	if t.IsAtmos {
		ct = "audio/mp4"
	} else if ct == "" {
		ct = "audio/flac"
	}
	obj := map[string]any{
		"id":           t.ID,
		"parent":       model.MakeEntityID("alb", alb),
		"isDir":        false,
		"title":        t.Title,
		"album":        alb,
		"artist":       art,
		"albumId":      model.MakeEntityID("alb", alb),
		"artistId":     model.MakeEntityID("art", art),
		"size":         t.SizeBytes,
		"contentType":  ct,
		"suffix":       t.Extension(),
		"duration":     t.Duration,
		"bitRate":      t.BitRate,
		"samplingRate": t.SampleRate,
		"bitDepth":     t.BitDepth,
		"genre":        t.Quality,
		"type":         "music",
		"mediaType":    "song",
	}
	if t.HasArtwork {
		obj["coverArt"] = t.ID
	}
	return obj
}

func (s *Server) writeSubsonicOK(w http.ResponseWriter, r *http.Request, body map[string]any) {
	if strings.EqualFold(r.FormValue("f"), "json") {
		env := map[string]any{
			"status":        "ok",
			"version":       "1.16.1",
			"type":          s.cfg.ServerName,
			"serverVersion": serverVersion,
			"openSubsonic":  true,
		}
		for k, v := range body {
			env[k] = v
		}
		writeJSON(w, http.StatusOK, map[string]any{"subsonic-response": env})
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><subsonic-response xmlns="http://subsonic.org/restapi" status="ok" version="1.16.1" type="%s" serverVersion="%s" openSubsonic="true"/>`,
		xmlEscape(s.cfg.ServerName), serverVersion)
}

func (s *Server) writeSubsonicError(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if strings.EqualFold(r.FormValue("f"), "json") {
		writeJSON(w, http.StatusOK, map[string]any{
			"subsonic-response": map[string]any{
				"status":        "failed",
				"version":       "1.16.1",
				"type":          s.cfg.ServerName,
				"serverVersion": serverVersion,
				"openSubsonic":  true,
				"error":         map[string]any{"code": code, "message": msg},
			},
		})
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><subsonic-response xmlns="http://subsonic.org/restapi" status="failed" version="1.16.1" type="%s" serverVersion="%s" openSubsonic="true"><error code="%d" message="%s"/></subsonic-response>`,
		xmlEscape(s.cfg.ServerName), serverVersion, code, xmlEscape(msg))
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func parseIntDefault(raw string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return def
	}
	return n
}
