package model

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"strings"
)

// Source represents a monitored Telegram channel, group, or forum topic.
type Source struct {
	Key           string `json:"key"`
	ChatID        int64  `json:"chat_id"`
	ChannelID     int64  `json:"channel_id,omitempty"`
	AccessHash    int64  `json:"access_hash,omitempty"`
	TopicID       int64  `json:"topic_id,omitempty"`
	Title         string `json:"title"`
	LastMessageID int64  `json:"last_message_id"`
	TrackCount    int    `json:"track_count"`
	Enabled       bool   `json:"enabled"`
}

// SplitPart describes a single Telegram message segment for split files (.001/.002) or split ZIPs.
type SplitPart struct {
	MsgID int64 `json:"msg_id"`
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Size  int64 `json:"size"`
}

// Track is a single playable song (standalone file, split archive, or ZIP entry).
type Track struct {
	ID            string      `json:"id"`
	SourceKey     string      `json:"source_key"`
	ChatID        int64       `json:"chat_id"`
	MsgID         int64       `json:"msg_id"`
	FileName      string      `json:"file_name"`
	Title         string      `json:"title"`
	Artist        string      `json:"artist"`
	Album         string      `json:"album"`
	Year          int         `json:"year,omitempty"`
	TrackNum      int         `json:"track_num,omitempty"`
	Duration      int         `json:"duration"`
	SizeBytes     int64       `json:"size_bytes"`
	Format        string      `json:"format"`
	MimeType      string      `json:"mime_type"`
	SampleRate    int         `json:"sample_rate"`
	BitDepth      int         `json:"bit_depth"`
	BitRate       int         `json:"bitrate"`
	Channels      int         `json:"channels,omitempty"`
	ISRC          string      `json:"isrc,omitempty"`
	IsAtmos       bool        `json:"is_atmos,omitempty"`
	Is360RA       bool        `json:"is_360ra,omitempty"`
	Quality       string      `json:"quality"`
	HasArtwork    bool        `json:"has_artwork,omitempty"`
	IsZipEntry    bool        `json:"is_zip_entry,omitempty"`
	ZipIndex      int         `json:"zip_index,omitempty"`
	ZipMethod     int         `json:"zip_method,omitempty"`
	ZipDataOffset int64       `json:"zip_data_offset,omitempty"`
	ZipCompSize   int64       `json:"zip_comp_size,omitempty"`
	Parts         []SplitPart `json:"parts,omitempty"`
	AddedAt       int64       `json:"added_at"`
}

// ArtistSummary is used by OpenSubsonic browsing endpoints.
type ArtistSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	AlbumCount int    `json:"album_count"`
	CoverArt   string `json:"cover_art,omitempty"`
}

// AlbumSummary is used by OpenSubsonic browsing endpoints.
type AlbumSummary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Artist    string `json:"artist"`
	ArtistID  string `json:"artist_id"`
	SongCount int    `json:"song_count"`
	Duration  int    `json:"duration"`
	Year      int    `json:"year,omitempty"`
	CoverArt  string `json:"cover_art,omitempty"`
}

// MakeTrackID generates a stable deterministic track ID from chat ID, message ID, and optional ZIP index.
func MakeTrackID(chatID, msgID int64, isZip bool, zipIdx int) string {
	if isZip {
		return fmt.Sprintf("%d_%d_%d", chatID, msgID, zipIdx)
	}
	return fmt.Sprintf("%d_%d", chatID, msgID)
}

// MakeEntityID produces deterministic OpenSubsonic IDs for artists and albums.
func MakeEntityID(prefix, name string) string {
	sum := md5.Sum([]byte(strings.ToLower(strings.TrimSpace(name))))
	return prefix + "_" + hex.EncodeToString(sum[:5])
}

// IsLossless reports whether the audio format is lossless.
func (t *Track) IsLossless() bool {
	switch strings.ToLower(t.Format) {
	case "flac", "alac", "wav", "aiff", "dsf", "dff", "wv", "ape", "tta", "tak", "thd", "mlp", "shn":
		return true
	default:
		return false
	}
}

// IsHiRes reports whether the track is hi-res lossless or DSD.
func (t *Track) IsHiRes() bool {
	if !t.IsLossless() {
		return false
	}
	fmtL := strings.ToLower(t.Format)
	return fmtL == "dsf" || fmtL == "dff" || t.BitDepth > 16 || t.SampleRate > 44100
}

// Tier returns the BitChord quality tier badge.
func (t *Track) Tier() string {
	switch {
	case t.IsAtmos:
		return "DOLBY_ATMOS"
	case t.Is360RA:
		return "360RA"
	case t.IsHiRes():
		return "HI_RES"
	case t.IsLossless():
		return "LOSSLESS"
	default:
		return "HIGH"
	}
}

// QualityScore ranks duplicate tracks so the best copy is retained.
func (t *Track) QualityScore() int {
	score := 0
	switch {
	case t.IsAtmos:
		score += 1000
	case t.Is360RA:
		score += 950
	case strings.EqualFold(t.Format, "dsf"), strings.EqualFold(t.Format, "dff"):
		score += 900
	case t.IsHiRes():
		score += 800
	case t.IsLossless():
		score += 600
	default:
		score += 200
	}
	if t.BitDepth > 16 {
		score += 40
	}
	if t.SampleRate > 48000 {
		score += 30
	}
	score += t.BitRate / 64
	if t.HasArtwork {
		score += 5
	}
	return score
}

// Extension returns a clean file suffix for Subsonic clients.
func (t *Track) Extension() string {
	if t.IsAtmos {
		return "m4a"
	}
	if t.Format != "" {
		return strings.ToLower(t.Format)
	}
	return "flac"
}
