package indexer

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"tms/internal/db"
	"tms/internal/model"
	"tms/internal/sniffer"
	tgp "tms/internal/tg"
	"tms/internal/zip"
)

var audioExts = map[string]bool{
	".flac": true, ".alac": true, ".wav": true, ".aiff": true, ".aif": true,
	".dsf": true, ".dff": true, ".wv": true, ".ape": true, ".mka": true,
	".mp3": true, ".m4a": true, ".m4b": true, ".aac": true, ".ogg": true,
	".opus": true, ".wma": true, ".ac3": true, ".eac3": true, ".ec3": true,
	".dts": true, ".thd": true, ".mlp": true, ".mha1": true, ".mhm1": true,
}

// IndexDocument inspects a Telegram document message, sniffs its header (or ZIP64 entries),
// caches its file location, and persists the track(s) into SQLite (WAL + FTS5).
func IndexDocument(
	ctx context.Context,
	store *db.Store,
	src *tgp.GotdSource,
	sourceKey string,
	chatID, msgID int64,
	doc *tg.Document,
) (int, error) {
	if doc == nil || doc.Size <= 0 {
		return 0, nil
	}
	fileName := extractDocFileName(doc)
	ext := strings.ToLower(filepath.Ext(fileName))
	if ext != ".zip" && !audioExts[ext] {
		return 0, nil
	}

	src.CacheLocation(chatID, msgID, doc, fileName)

	if ext == ".zip" {
		return indexZip(ctx, store, src, sourceKey, chatID, msgID, doc, fileName)
	}

	probeTrack := &model.Track{
		ChatID:    chatID,
		MsgID:     msgID,
		SizeBytes: doc.Size,
	}
	headLen := min(doc.Size, int64(128*1024))
	head, err := readAllRange(ctx, src, probeTrack, 0, headLen)
	if err != nil {
		return 0, err
	}
	meta := sniffer.ParseHeader(head, fileName)
	track := buildTrack(sourceKey, chatID, msgID, fileName, doc.Size, meta, false, 0, 0, 0, 0)
	if err := store.UpsertTrack(ctx, track); err != nil {
		return 0, err
	}
	return 1, nil
}

func indexZip(
	ctx context.Context,
	store *db.Store,
	src *tgp.GotdSource,
	sourceKey string,
	chatID, msgID int64,
	doc *tg.Document,
	fileName string,
) (int, error) {
	probeTrack := &model.Track{
		ChatID:    chatID,
		MsgID:     msgID,
		SizeBytes: doc.Size,
	}
	readFn := func(off, length int64) ([]byte, error) {
		return readAllRange(ctx, src, probeTrack, off, length)
	}
	entries, err := zip.ListAudioEntries(readFn, doc.Size)
	if err != nil {
		return 0, err
	}

	indexed := 0
	for i := range entries {
		e := &entries[i]
		if err := zip.ResolveDataOffset(readFn, e); err != nil {
			continue
		}
		var meta sniffer.Meta
		if e.Method == 0 && e.Size > 0 {
			headLen := min(e.Size, int64(128*1024))
			if head, err := readAllRange(ctx, src, probeTrack, e.DataOffset, headLen); err == nil {
				meta = sniffer.ParseHeader(head, e.DisplayName)
			} else {
				meta = sniffer.ParseHeader(nil, e.DisplayName)
			}
		} else {
			meta = sniffer.ParseHeader(nil, e.DisplayName)
		}
		track := buildTrack(
			sourceKey, chatID, msgID, e.DisplayName, e.Size, meta,
			true, e.Index, int(e.Method), e.DataOffset, e.CompSize,
		)
		track.Parts = []model.SplitPart{{
			MsgID: msgID,
			Start: 0,
			End:   doc.Size,
			Size:  doc.Size,
		}}
		if err := store.UpsertTrack(ctx, track); err == nil {
			indexed++
		}
	}
	_ = fileName
	return indexed, nil
}

func buildTrack(
	sourceKey string,
	chatID, msgID int64,
	fileName string,
	sizeBytes int64,
	meta sniffer.Meta,
	isZip bool,
	zipIdx, zipMethod int,
	zipDataOffset, zipCompSize int64,
) model.Track {
	return model.Track{
		ID:            model.MakeTrackID(chatID, msgID, isZip, zipIdx),
		SourceKey:     sourceKey,
		ChatID:        chatID,
		MsgID:         msgID,
		FileName:      fileName,
		Title:         meta.Title,
		Artist:        meta.Artist,
		Album:         meta.Album,
		Year:          meta.Year,
		TrackNum:      meta.TrackNum,
		Duration:      meta.Duration,
		SizeBytes:     sizeBytes,
		Format:        meta.Format,
		MimeType:      meta.MimeType,
		SampleRate:    meta.SampleRate,
		BitDepth:      meta.BitDepth,
		BitRate:       meta.BitRate,
		Channels:      meta.Channels,
		ISRC:          meta.ISRC,
		IsAtmos:       meta.IsAtmos,
		Is360RA:       meta.Is360RA,
		Quality:       meta.Quality,
		HasArtwork:    meta.HasArtwork,
		IsZipEntry:    isZip,
		ZipIndex:      zipIdx,
		ZipMethod:     zipMethod,
		ZipDataOffset: zipDataOffset,
		ZipCompSize:   zipCompSize,
		AddedAt:       time.Now().Unix(),
	}
}

func readAllRange(ctx context.Context, src *tgp.GotdSource, t *model.Track, start, length int64) ([]byte, error) {
	rc, err := src.OpenRange(ctx, t, start, length)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func extractDocFileName(doc *tg.Document) string {
	for _, attr := range doc.Attributes {
		if fn, ok := attr.(*tg.DocumentAttributeFilename); ok && fn.FileName != "" {
			return fn.FileName
		}
	}
	return ""
}
