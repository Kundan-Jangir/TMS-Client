package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"tms/internal/model"
)

// Store wraps SQLite (WAL + FTS5) for fast, single-file local music indexing.
type Store struct {
	sql *sql.DB
}

// Open opens (or creates) the SQLite database with WAL + FTS5 tuned for mobile.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=cache_size(-8000)&_pragma=foreign_keys(ON)",
		filepath.ToSlash(dbPath),
	)
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(4)
	sdb.SetMaxIdleConns(2)

	s := &Store{sql: sdb}
	if err := s.migrate(); err != nil {
		_ = sdb.Close()
		return nil, err
	}
	return s, nil
}

// Close cleanly closes the underlying database handle.
func (s *Store) Close() error {
	return s.sql.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS sources (
	key TEXT PRIMARY KEY,
	chat_id INTEGER NOT NULL,
	channel_id INTEGER NOT NULL DEFAULT 0,
	access_hash INTEGER NOT NULL DEFAULT 0,
	topic_id INTEGER NOT NULL DEFAULT 0,
	title TEXT NOT NULL,
	last_message_id INTEGER NOT NULL DEFAULT 0,
	track_count INTEGER NOT NULL DEFAULT 0,
	enabled INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS tracks (
	id TEXT PRIMARY KEY,
	source_key TEXT NOT NULL,
	chat_id INTEGER NOT NULL,
	msg_id INTEGER NOT NULL,
	file_name TEXT NOT NULL,
	title TEXT NOT NULL,
	artist TEXT NOT NULL,
	album TEXT NOT NULL,
	year INTEGER NOT NULL DEFAULT 0,
	track_num INTEGER NOT NULL DEFAULT 0,
	duration INTEGER NOT NULL DEFAULT 0,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	format TEXT NOT NULL DEFAULT '',
	mime_type TEXT NOT NULL DEFAULT '',
	sample_rate INTEGER NOT NULL DEFAULT 44100,
	bit_depth INTEGER NOT NULL DEFAULT 16,
	bitrate INTEGER NOT NULL DEFAULT 0,
	channels INTEGER NOT NULL DEFAULT 2,
	isrc TEXT NOT NULL DEFAULT '',
	is_atmos INTEGER NOT NULL DEFAULT 0,
	is_360ra INTEGER NOT NULL DEFAULT 0,
	quality TEXT NOT NULL DEFAULT '',
	has_artwork INTEGER NOT NULL DEFAULT 0,
	is_zip_entry INTEGER NOT NULL DEFAULT 0,
	zip_index INTEGER NOT NULL DEFAULT 0,
	zip_method INTEGER NOT NULL DEFAULT 0,
	zip_data_offset INTEGER NOT NULL DEFAULT 0,
	zip_comp_size INTEGER NOT NULL DEFAULT 0,
	parts_json TEXT NOT NULL DEFAULT '',
	added_at INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_tracks_source ON tracks(source_key);
CREATE INDEX IF NOT EXISTS idx_tracks_chat_msg ON tracks(chat_id, msg_id);
CREATE INDEX IF NOT EXISTS idx_tracks_artist ON tracks(artist COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_tracks_album ON tracks(album COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_tracks_isrc ON tracks(isrc);

CREATE VIRTUAL TABLE IF NOT EXISTS tracks_fts USING fts5(
	id UNINDEXED,
	title,
	artist,
	album,
	file_name,
	quality,
	tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS tracks_ai AFTER INSERT ON tracks BEGIN
	INSERT INTO tracks_fts(id, title, artist, album, file_name, quality)
	VALUES (new.id, new.title, new.artist, new.album, new.file_name, new.quality);
END;

CREATE TRIGGER IF NOT EXISTS tracks_ad AFTER DELETE ON tracks BEGIN
	DELETE FROM tracks_fts WHERE id = old.id;
END;

CREATE TRIGGER IF NOT EXISTS tracks_au AFTER UPDATE ON tracks BEGIN
	DELETE FROM tracks_fts WHERE id = old.id;
	INSERT INTO tracks_fts(id, title, artist, album, file_name, quality)
	VALUES (new.id, new.title, new.artist, new.album, new.file_name, new.quality);
END;

CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`
	_, err := s.sql.Exec(schema)
	if err != nil {
		return err
	}
	// Safe additive migrations for existing music.db files (ignore error if column already exists).
	_, _ = s.sql.Exec(`ALTER TABLE sources ADD COLUMN channel_id INTEGER NOT NULL DEFAULT 0`)
	_, _ = s.sql.Exec(`ALTER TABLE sources ADD COLUMN access_hash INTEGER NOT NULL DEFAULT 0`)
	return nil
}

// UpsertSource inserts or updates a monitored Telegram source.
func (s *Store) UpsertSource(ctx context.Context, src model.Source) error {
	en := 0
	if src.Enabled {
		en = 1
	}
	_, err := s.sql.ExecContext(ctx, `
INSERT INTO sources(key, chat_id, channel_id, access_hash, topic_id, title, last_message_id, track_count, enabled)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(key) DO UPDATE SET
	title=excluded.title,
	channel_id=CASE WHEN excluded.channel_id != 0 THEN excluded.channel_id ELSE sources.channel_id END,
	access_hash=CASE WHEN excluded.access_hash != 0 THEN excluded.access_hash ELSE sources.access_hash END,
	last_message_id=MAX(sources.last_message_id, excluded.last_message_id),
	track_count=MAX(sources.track_count, excluded.track_count),
	enabled=excluded.enabled
`, src.Key, src.ChatID, src.ChannelID, src.AccessHash, src.TopicID, src.Title, src.LastMessageID, src.TrackCount, en)
	return err
}

// ListSources returns all configured sources with accurate live track counts.
func (s *Store) ListSources(ctx context.Context) ([]model.Source, error) {
	rows, err := s.sql.QueryContext(ctx, `
SELECT s.key, s.chat_id, s.channel_id, s.access_hash, s.topic_id, s.title, s.last_message_id,
       (SELECT COUNT(*) FROM tracks t WHERE t.source_key = s.key) AS live_count,
       s.enabled
FROM sources s ORDER BY lower(s.title)
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Source
	for rows.Next() {
		var src model.Source
		var en int
		if err := rows.Scan(&src.Key, &src.ChatID, &src.ChannelID, &src.AccessHash, &src.TopicID, &src.Title, &src.LastMessageID, &src.TrackCount, &en); err != nil {
			return nil, err
		}
		src.Enabled = en != 0
		out = append(out, src)
	}
	return out, rows.Err()
}

// DeleteSource removes a source and all its indexed tracks.
func (s *Store) DeleteSource(ctx context.Context, key string) error {
	tx, err := s.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM tracks WHERE source_key = ?`, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sources WHERE key = ?`, key); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertTrack inserts or replaces a single track in SQLite (triggers update FTS5).
func (s *Store) UpsertTrack(ctx context.Context, t model.Track) error {
	if t.AddedAt == 0 {
		t.AddedAt = time.Now().Unix()
	}
	partsJSON := ""
	if len(t.Parts) > 0 {
		b, _ := json.Marshal(t.Parts)
		partsJSON = string(b)
	}
	_, err := s.sql.ExecContext(ctx, `
INSERT INTO tracks(
	id, source_key, chat_id, msg_id, file_name, title, artist, album,
	year, track_num, duration, size_bytes, format, mime_type,
	sample_rate, bit_depth, bitrate, channels, isrc,
	is_atmos, is_360ra, quality, has_artwork,
	is_zip_entry, zip_index, zip_method, zip_data_offset, zip_comp_size,
	parts_json, added_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	title=excluded.title, artist=excluded.artist, album=excluded.album,
	year=excluded.year, track_num=excluded.track_num, duration=excluded.duration,
	size_bytes=excluded.size_bytes, format=excluded.format, mime_type=excluded.mime_type,
	sample_rate=excluded.sample_rate, bit_depth=excluded.bit_depth, bitrate=excluded.bitrate,
	channels=excluded.channels, isrc=excluded.isrc,
	is_atmos=excluded.is_atmos, is_360ra=excluded.is_360ra, quality=excluded.quality,
	has_artwork=excluded.has_artwork, zip_method=excluded.zip_method,
	zip_data_offset=excluded.zip_data_offset, zip_comp_size=excluded.zip_comp_size,
	parts_json=excluded.parts_json
`,
		t.ID, t.SourceKey, t.ChatID, t.MsgID, t.FileName, t.Title, t.Artist, t.Album,
		t.Year, t.TrackNum, t.Duration, t.SizeBytes, t.Format, t.MimeType,
		t.SampleRate, t.BitDepth, t.BitRate, t.Channels, strings.ToUpper(t.ISRC),
		boolInt(t.IsAtmos), boolInt(t.Is360RA), t.Quality, boolInt(t.HasArtwork),
		boolInt(t.IsZipEntry), t.ZipIndex, t.ZipMethod, t.ZipDataOffset, t.ZipCompSize,
		partsJSON, t.AddedAt,
	)
	return err
}

// TrackCount returns the total number of indexed tracks.
func (s *Store) TrackCount(ctx context.Context) (int, error) {
	var n int
	err := s.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks`).Scan(&n)
	return n, err
}

// GetTrack fetches a track by its ID.
func (s *Store) GetTrack(ctx context.Context, id string) (*model.Track, error) {
	row := s.sql.QueryRowContext(ctx, selectTrackCols+` FROM tracks WHERE id = ?`, id)
	t, err := scanTrack(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// Search performs fast FTS5 prefix search across title, artist, album, filename, and quality.
func (s *Store) Search(ctx context.Context, query string, limit, offset int) ([]model.Track, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	ftsQ := buildFTSQuery(query)
	if ftsQ == "" {
		rows, err := s.sql.QueryContext(ctx, selectTrackCols+` FROM tracks ORDER BY added_at DESC LIMIT ? OFFSET ?`, limit, offset)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanTracks(rows)
	}
	rows, err := s.sql.QueryContext(ctx, `
SELECT t.id, t.source_key, t.chat_id, t.msg_id, t.file_name, t.title, t.artist, t.album,
       t.year, t.track_num, t.duration, t.size_bytes, t.format, t.mime_type,
       t.sample_rate, t.bit_depth, t.bitrate, t.channels, t.isrc,
       t.is_atmos, t.is_360ra, t.quality, t.has_artwork,
       t.is_zip_entry, t.zip_index, t.zip_method, t.zip_data_offset, t.zip_comp_size,
       t.parts_json, t.added_at
FROM tracks_fts f
JOIN tracks t ON t.id = f.id
WHERE tracks_fts MATCH ?
ORDER BY bm25(tracks_fts, 10.0, 6.0, 4.0, 2.0, 1.0)
LIMIT ? OFFSET ?
`, ftsQ, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTracks(rows)
}

// FindByISRC looks up tracks matching an exact ISRC code.
func (s *Store) FindByISRC(ctx context.Context, code string) ([]model.Track, error) {
	clean := strings.ToUpper(strings.TrimSpace(code))
	if clean == "" {
		return nil, nil
	}
	rows, err := s.sql.QueryContext(ctx, selectTrackCols+` FROM tracks WHERE isrc = ?`, clean)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTracks(rows)
}

// RandomTracks returns up to limit random tracks.
func (s *Store) RandomTracks(ctx context.Context, limit int) ([]model.Track, error) {
	if limit <= 0 || limit > 200 {
		limit = 25
	}
	rows, err := s.sql.QueryContext(ctx, selectTrackCols+` FROM tracks ORDER BY RANDOM() LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTracks(rows)
}

// ListArtists returns aggregated artist summaries.
func (s *Store) ListArtists(ctx context.Context) ([]model.ArtistSummary, error) {
	rows, err := s.sql.QueryContext(ctx, `
SELECT artist, COUNT(DISTINCT album) AS album_count,
       MAX(CASE WHEN has_artwork=1 THEN id ELSE '' END) AS cover_art
FROM tracks
GROUP BY lower(artist)
ORDER BY lower(artist)
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.ArtistSummary
	for rows.Next() {
		var a model.ArtistSummary
		if err := rows.Scan(&a.Name, &a.AlbumCount, &a.CoverArt); err != nil {
			return nil, err
		}
		if a.Name == "" {
			a.Name = "Unknown Artist"
		}
		a.ID = model.MakeEntityID("art", a.Name)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListAlbums returns paginated album summaries.
func (s *Store) ListAlbums(ctx context.Context, limit, offset int, order string) ([]model.AlbumSummary, error) {
	if limit <= 0 || limit > 500 {
		limit = 40
	}
	orderSQL := "lower(album)"
	switch order {
	case "newest", "recent":
		orderSQL = "MAX(added_at) DESC"
	case "random":
		orderSQL = "RANDOM()"
	}
	rows, err := s.sql.QueryContext(ctx, `
SELECT album, artist, COUNT(*) AS song_count, SUM(duration) AS total_dur,
       MAX(year) AS yr, MAX(CASE WHEN has_artwork=1 THEN id ELSE '' END) AS cover_art
FROM tracks
GROUP BY lower(album), lower(artist)
ORDER BY `+orderSQL+`
LIMIT ? OFFSET ?
`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.AlbumSummary
	for rows.Next() {
		var a model.AlbumSummary
		if err := rows.Scan(&a.Name, &a.Artist, &a.SongCount, &a.Duration, &a.Year, &a.CoverArt); err != nil {
			return nil, err
		}
		if a.Name == "" {
			a.Name = "Singles"
		}
		if a.Artist == "" {
			a.Artist = "Unknown Artist"
		}
		a.ID = model.MakeEntityID("alb", a.Name)
		a.ArtistID = model.MakeEntityID("art", a.Artist)
		out = append(out, a)
	}
	return out, rows.Err()
}

// TracksByAlbumID finds all tracks belonging to a deterministic album ID.
func (s *Store) TracksByAlbumID(ctx context.Context, albumID string) ([]model.Track, error) {
	rows, err := s.sql.QueryContext(ctx, selectTrackCols+` FROM tracks ORDER BY track_num ASC, lower(title) ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all, err := scanTracks(rows)
	if err != nil {
		return nil, err
	}
	var matched []model.Track
	for _, t := range all {
		alb := t.Album
		if alb == "" {
			alb = "Singles"
		}
		if model.MakeEntityID("alb", alb) == albumID {
			matched = append(matched, t)
		}
	}
	return matched, nil
}

// SetSetting stores a key/value setting in SQLite.
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.sql.ExecContext(ctx, `
INSERT INTO settings(key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value
`, key, value)
	return err
}

// GetSetting retrieves a setting value from SQLite.
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.sql.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

const selectTrackCols = `
SELECT id, source_key, chat_id, msg_id, file_name, title, artist, album,
       year, track_num, duration, size_bytes, format, mime_type,
       sample_rate, bit_depth, bitrate, channels, isrc,
       is_atmos, is_360ra, quality, has_artwork,
       is_zip_entry, zip_index, zip_method, zip_data_offset, zip_comp_size,
       parts_json, added_at`

type scannable interface {
	Scan(dest ...any) error
}

func scanTrack(r scannable) (model.Track, error) {
	var t model.Track
	var isAtmos, is360, hasArt, isZip int
	var partsJSON string
	err := r.Scan(
		&t.ID, &t.SourceKey, &t.ChatID, &t.MsgID, &t.FileName, &t.Title, &t.Artist, &t.Album,
		&t.Year, &t.TrackNum, &t.Duration, &t.SizeBytes, &t.Format, &t.MimeType,
		&t.SampleRate, &t.BitDepth, &t.BitRate, &t.Channels, &t.ISRC,
		&isAtmos, &is360, &t.Quality, &hasArt,
		&isZip, &t.ZipIndex, &t.ZipMethod, &t.ZipDataOffset, &t.ZipCompSize,
		&partsJSON, &t.AddedAt,
	)
	if err != nil {
		return t, err
	}
	t.IsAtmos = isAtmos != 0
	t.Is360RA = is360 != 0
	t.HasArtwork = hasArt != 0
	t.IsZipEntry = isZip != 0
	if partsJSON != "" {
		_ = json.Unmarshal([]byte(partsJSON), &t.Parts)
	}
	return t, nil
}

func scanTracks(rows *sql.Rows) ([]model.Track, error) {
	var out []model.Track
	for rows.Next() {
		t, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func buildFTSQuery(raw string) string {
	fields := strings.Fields(strings.Trim(raw, `"'`))
	if len(fields) == 0 {
		return ""
	}
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r > 127 {
				return r
			}
			return -1
		}, f)
		if clean != "" {
			tokens = append(tokens, clean+"*")
		}
	}
	return strings.Join(tokens, " AND ")
}
