package indexer

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"

	"tms/internal/db"
	"tms/internal/model"
	tgp "tms/internal/tg"
)

// ProgressFn receives live status updates during a channel history scan.
type ProgressFn func(indexed int, lastMsgID int64, status string)

// ResolveChannel resolves a @username, https://t.me/username link, or numeric chat ID
// into an InputPeerClass, canonical negative Bot-API-style chatID, and display title.
func ResolveChannel(ctx context.Context, api *tg.Client, src *tgp.GotdSource, raw string) (tg.InputPeerClass, int64, string, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return nil, 0, "", fmt.Errorf("channel username or ID is required")
	}

	// Normalize t.me links.
	lower := strings.ToLower(input)
	for _, prefix := range []string{"https://t.me/", "http://t.me/", "t.me/"} {
		if strings.HasPrefix(lower, prefix) {
			input = input[len(prefix):]
			break
		}
	}
	input = strings.TrimPrefix(input, "c/")
	if idx := strings.IndexByte(input, '/'); idx >= 0 {
		input = input[:idx]
	}
	input = strings.TrimPrefix(input, "@")

	// Numeric ID lookup via user's dialogs (gives us access_hash).
	if idVal, err := strconv.ParseInt(input, 10, 64); err == nil {
		targetID := idVal
		if strings.HasPrefix(input, "-100") {
			targetID, _ = strconv.ParseInt(strings.TrimPrefix(input, "-100"), 10, 64)
		} else if targetID < 0 {
			targetID = -targetID
		}
		dlgRes, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetPeer: &tg.InputPeerEmpty{},
			Limit:      100,
		})
		if err != nil {
			return nil, 0, "", err
		}
		var chats []tg.ChatClass
		switch v := dlgRes.(type) {
		case *tg.MessagesDialogs:
			chats = v.Chats
		case *tg.MessagesDialogsSlice:
			chats = v.Chats
		}
		for _, cc := range chats {
			switch c := cc.(type) {
			case *tg.Channel:
				if c.ID == targetID {
					chatID := -1000000000000 - c.ID
					src.CacheChannelPeer(chatID, c.ID, c.AccessHash)
					return &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, chatID, c.Title, nil
				}
			case *tg.Chat:
				if c.ID == targetID {
					chatID := -c.ID
					return &tg.InputPeerChat{ChatID: c.ID}, chatID, c.Title, nil
				}
			}
		}
		return nil, 0, "", fmt.Errorf("channel %s not found in your Telegram dialogs", raw)
	}

	// Username resolution.
	resolved, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: input})
	if err != nil {
		return nil, 0, "", err
	}
	for _, cc := range resolved.Chats {
		switch c := cc.(type) {
		case *tg.Channel:
			chatID := -1000000000000 - c.ID
			src.CacheChannelPeer(chatID, c.ID, c.AccessHash)
			return &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, chatID, c.Title, nil
		case *tg.Chat:
			chatID := -c.ID
			return &tg.InputPeerChat{ChatID: c.ID}, chatID, c.Title, nil
		}
	}
	return nil, 0, "", fmt.Errorf("username @%s did not resolve to a channel or group", input)
}

// ScanChannelHistory walks backwards through channel messages and indexes all audio & ZIP64 files.
func ScanChannelHistory(
	ctx context.Context,
	store *db.Store,
	src *tgp.GotdSource,
	api *tg.Client,
	peer tg.InputPeerClass,
	chatID int64,
	title string,
	onProgress ProgressFn,
) (int, error) {
	sourceKey := strconv.FormatInt(chatID, 10)
	var chanID, accessHash int64
	if pc, ok := peer.(*tg.InputPeerChannel); ok {
		chanID = pc.ChannelID
		accessHash = pc.AccessHash
	}
	_ = store.UpsertSource(ctx, model.Source{
		Key:        sourceKey,
		ChatID:     chatID,
		ChannelID:  chanID,
		AccessHash: accessHash,
		Title:      title,
		Enabled:    true,
	})

	offsetID := 0
	totalIndexed := 0
	var maxMsgID int64

	for {
		select {
		case <-ctx.Done():
			return totalIndexed, ctx.Err()
		default:
		}

		if onProgress != nil {
			onProgress(totalIndexed, maxMsgID, fmt.Sprintf("Scanning %s (offset %d)...", title, offsetID))
		}

		res, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
			Peer:     peer,
			OffsetID: offsetID,
			Limit:    100,
		})
		if err != nil {
			return totalIndexed, err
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
		if len(msgs) == 0 {
			break
		}

		for _, mc := range msgs {
			m, ok := mc.(*tg.Message)
			if !ok {
				continue
			}
			if offsetID == 0 || m.ID < offsetID {
				offsetID = m.ID
			}
			if int64(m.ID) > maxMsgID {
				maxMsgID = int64(m.ID)
			}
			media, ok := m.Media.(*tg.MessageMediaDocument)
			if !ok {
				continue
			}
			doc, ok := media.Document.(*tg.Document)
			if !ok {
				continue
			}
			n, ierr := IndexDocument(ctx, store, src, sourceKey, chatID, int64(m.ID), doc)
			if ierr == nil && n > 0 {
				totalIndexed += n
			}
		}

		_ = store.UpsertSource(ctx, model.Source{
			Key:           sourceKey,
			ChatID:        chatID,
			ChannelID:     chanID,
			AccessHash:    accessHash,
			Title:         title,
			LastMessageID: maxMsgID,
			TrackCount:    totalIndexed,
			Enabled:       true,
		})

		if len(msgs) < 100 {
			break
		}
	}

	if onProgress != nil {
		onProgress(totalIndexed, maxMsgID, fmt.Sprintf("Done: %d tracks indexed from %s", totalIndexed, title))
	}
	return totalIndexed, nil
}
