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

// ChannelInfo describes a Telegram channel or group visible to the logged-in user.
type ChannelInfo struct {
	ChatID     int64  `json:"chat_id"`
	Title      string `json:"title"`
	Username   string `json:"username,omitempty"`
	IsPrivate  bool   `json:"is_private"`
	ChannelID  int64  `json:"channel_id,omitempty"`
	AccessHash int64  `json:"access_hash,omitempty"`
}

// ListUserChannels paginates through all user dialogs and returns channels/groups (public & private).
func ListUserChannels(ctx context.Context, api *tg.Client) ([]ChannelInfo, error) {
	var out []ChannelInfo
	seen := make(map[int64]bool)

	var (
		offsetDate int
		offsetID   int
		offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	)

	for page := 0; page < 15; page++ { // up to ~1,500 dialogs
		res, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetDate: offsetDate,
			OffsetID:   offsetID,
			OffsetPeer: offsetPeer,
			Limit:      100,
		})
		if err != nil {
			return out, err
		}
		var (
			chats    []tg.ChatClass
			dialogs  []tg.DialogClass
			messages []tg.MessageClass
		)
		switch v := res.(type) {
		case *tg.MessagesDialogs:
			chats, dialogs, messages = v.Chats, v.Dialogs, v.Messages
		case *tg.MessagesDialogsSlice:
			chats, dialogs, messages = v.Chats, v.Dialogs, v.Messages
		}
		if len(chats) == 0 && len(dialogs) == 0 {
			break
		}

		chatMap := make(map[int64]tg.ChatClass, len(chats))
		for _, cc := range chats {
			switch c := cc.(type) {
			case *tg.Channel:
				chatMap[c.ID] = c
				chatID := -1000000000000 - c.ID
				if !seen[chatID] {
					seen[chatID] = true
					out = append(out, ChannelInfo{
						ChatID:     chatID,
						Title:      c.Title,
						Username:   c.Username,
						IsPrivate:  c.Username == "",
						ChannelID:  c.ID,
						AccessHash: c.AccessHash,
					})
				}
			case *tg.Chat:
				chatMap[c.ID] = c
				chatID := -c.ID
				if !seen[chatID] {
					seen[chatID] = true
					out = append(out, ChannelInfo{
						ChatID:    chatID,
						Title:     c.Title,
						IsPrivate: true,
					})
				}
			}
		}

		if len(dialogs) < 100 {
			break
		}

		// Advance pagination cursor using the last dialog entry.
		lastMsgDate := 0
		lastMsgID := 0
		msgDates := make(map[int]int, len(messages))
		for _, mc := range messages {
			if m, ok := mc.(*tg.Message); ok {
				msgDates[m.ID] = m.Date
			}
		}
		lastDlg, ok := dialogs[len(dialogs)-1].(*tg.Dialog)
		if !ok {
			break
		}
		lastMsgID = lastDlg.TopMessage
		lastMsgDate = msgDates[lastMsgID]
		switch p := lastDlg.Peer.(type) {
		case *tg.PeerChannel:
			if c, ok := chatMap[p.ChannelID].(*tg.Channel); ok {
				offsetPeer = &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}
			} else {
				return out, nil
			}
		case *tg.PeerChat:
			offsetPeer = &tg.InputPeerChat{ChatID: p.ChatID}
		default:
			offsetPeer = &tg.InputPeerEmpty{}
		}
		if lastMsgID == offsetID && lastMsgDate == offsetDate {
			break
		}
		offsetID = lastMsgID
		offsetDate = lastMsgDate
	}
	return out, nil
}

// ResolveChannel resolves a @username, public t.me link, private invite link (t.me/+hash or joinchat/hash),
// private message link (t.me/c/<id>/<msg>), or numeric chat ID into an InputPeerClass.
func ResolveChannel(ctx context.Context, api *tg.Client, src *tgp.GotdSource, raw string) (tg.InputPeerClass, int64, string, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return nil, 0, "", fmt.Errorf("channel username, invite link, or ID is required")
	}

	// Normalize t.me links.
	lower := strings.ToLower(input)
	for _, prefix := range []string{"https://t.me/", "http://t.me/", "t.me/", "https://telegram.me/", "telegram.me/"} {
		if strings.HasPrefix(lower, prefix) {
			input = input[len(prefix):]
			break
		}
	}

	// 1. Private invite link: t.me/+HASH or t.me/joinchat/HASH
	if strings.HasPrefix(input, "+") || strings.HasPrefix(strings.ToLower(input), "joinchat/") {
		hash := strings.TrimPrefix(input, "+")
		if strings.HasPrefix(strings.ToLower(hash), "joinchat/") {
			hash = hash[len("joinchat/"):]
		}
		if idx := strings.IndexAny(hash, "/?"); idx >= 0 {
			hash = hash[:idx]
		}
		return resolveInviteHash(ctx, api, src, hash)
	}

	// Strip /c/ prefix and trailing message IDs (e.g. t.me/c/1234567890/42 -> 1234567890).
	input = strings.TrimPrefix(input, "c/")
	if idx := strings.IndexAny(input, "/?"); idx >= 0 {
		input = input[:idx]
	}
	input = strings.TrimPrefix(input, "@")

	// 2. Numeric ID lookup across ALL user dialogs (paginated).
	if idVal, err := strconv.ParseInt(input, 10, 64); err == nil {
		targetID := idVal
		if strings.HasPrefix(input, "-100") {
			targetID, _ = strconv.ParseInt(strings.TrimPrefix(input, "-100"), 10, 64)
		} else if targetID < 0 {
			targetID = -targetID
		}
		channels, err := ListUserChannels(ctx, api)
		if err != nil {
			return nil, 0, "", err
		}
		for _, c := range channels {
			if c.ChannelID == targetID || -c.ChatID == targetID {
				if c.ChannelID != 0 {
					src.CacheChannelPeer(c.ChatID, c.ChannelID, c.AccessHash)
					return &tg.InputPeerChannel{ChannelID: c.ChannelID, AccessHash: c.AccessHash}, c.ChatID, c.Title, nil
				}
				return &tg.InputPeerChat{ChatID: -c.ChatID}, c.ChatID, c.Title, nil
			}
		}
		return nil, 0, "", fmt.Errorf("private channel %s not found in your dialogs — make sure you joined it first or use its invite link", raw)
	}

	// 3. Public @username resolution.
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

func resolveInviteHash(ctx context.Context, api *tg.Client, src *tgp.GotdSource, hash string) (tg.InputPeerClass, int64, string, error) {
	if hash == "" {
		return nil, 0, "", fmt.Errorf("invalid invite link")
	}
	invite, err := api.MessagesCheckChatInvite(ctx, hash)
	if err != nil {
		return nil, 0, "", fmt.Errorf("invite check failed: %w", err)
	}
	switch v := invite.(type) {
	case *tg.ChatInviteAlready:
		return peerFromChatClass(src, v.Chat)
	case *tg.ChatInvitePeek:
		return peerFromChatClass(src, v.Chat)
	case *tg.ChatInvite:
		res, err := api.MessagesImportChatInvite(ctx, hash)
		if err != nil {
			return nil, 0, "", fmt.Errorf("failed to join private channel (%s): %w", v.Title, err)
		}
		if okRes, ok := res.(*tg.MessagesChatInviteJoinResultOk); ok {
			if u, ok := okRes.Updates.(*tg.Updates); ok && len(u.Chats) > 0 {
				return peerFromChatClass(src, u.Chats[0])
			}
		}
		return nil, 0, "", fmt.Errorf("joined %s, please pick it from your channel list", v.Title)
	default:
		return nil, 0, "", fmt.Errorf("unsupported invite response")
	}
}

func peerFromChatClass(src *tgp.GotdSource, cc tg.ChatClass) (tg.InputPeerClass, int64, string, error) {
	switch c := cc.(type) {
	case *tg.Channel:
		chatID := -1000000000000 - c.ID
		src.CacheChannelPeer(chatID, c.ID, c.AccessHash)
		return &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, chatID, c.Title, nil
	case *tg.Chat:
		chatID := -c.ID
		return &tg.InputPeerChat{ChatID: c.ID}, chatID, c.Title, nil
	default:
		return nil, 0, "", fmt.Errorf("invite did not return a channel or group")
	}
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
