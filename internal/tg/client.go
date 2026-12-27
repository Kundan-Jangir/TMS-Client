package tg

import (
	"context"
	"errors"
	"io"

	"tms/internal/model"
)

// ErrNotConnected is returned when streaming is requested before Telegram login is active.
var ErrNotConnected = errors.New("telegram client not connected")

// ByteSource provides random-access byte-range streaming for indexed Telegram tracks.
// Implementations backed by gotd/td (user session + worker bot pool) satisfy this interface.
type ByteSource interface {
	// Ready reports whether at least one MTProto session is authenticated and connected.
	Ready() bool
	// OpenRange returns an io.ReadCloser streaming [start, start+length) bytes of the logical file.
	OpenRange(ctx context.Context, t *model.Track, start, length int64) (io.ReadCloser, error)
	// Artwork returns embedded cover art JPEG/PNG bytes for the track, if available.
	Artwork(ctx context.Context, t *model.Track) ([]byte, string, error)
}

// StubSource is a safe placeholder used until Telegram credentials/session are configured.
type StubSource struct{}

func (StubSource) Ready() bool { return false }

func (StubSource) OpenRange(context.Context, *model.Track, int64, int64) (io.ReadCloser, error) {
	return nil, ErrNotConnected
}

func (StubSource) Artwork(context.Context, *model.Track) ([]byte, string, error) {
	return nil, "", ErrNotConnected
}
