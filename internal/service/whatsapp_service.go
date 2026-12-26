package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/ports"
)

// WhatsAppServiceImpl implements ports.WhatsAppService orchestrating messaging and anti-ban safeguards.
type WhatsAppServiceImpl struct {
	client     ports.WhatsAppClientPort
	guard      ports.AntiBanGuardPort
	store      ports.SessionStorePort
	audioProc  ports.AudioProcessorPort
	autoTyping bool
}

var _ ports.WhatsAppService = (*WhatsAppServiceImpl)(nil)

func NewWhatsAppService(
	client ports.WhatsAppClientPort,
	guard ports.AntiBanGuardPort,
	store ports.SessionStorePort,
	audioProc ports.AudioProcessorPort,
) *WhatsAppServiceImpl {
	return &WhatsAppServiceImpl{
		client:     client,
		guard:      guard,
		store:      store,
		audioProc:  audioProc,
		autoTyping: true,
	}
}

// SetAutoTyping enables or disables automatic composing/paused presence before text dispatch.
func (w *WhatsAppServiceImpl) SetAutoTyping(enabled bool) {
	w.autoTyping = enabled
}

func isDirectChatJID(recipient string) bool {
	if recipient == "" || recipient == "status@broadcast" {
		return false
	}
	return !strings.HasSuffix(recipient, "@g.us") && !strings.HasSuffix(recipient, "@broadcast")
}

func isRestrictionError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "463") ||
		strings.Contains(s, "reachout") ||
		strings.Contains(s, "timelock") ||
		strings.Contains(s, "restricted") ||
		strings.Contains(s, "tempban") ||
		strings.Contains(s, "temporarily banned")
}

func computeTypingDuration(content string, isColdChat bool) time.Duration {
	runeLen := utf8.RuneCountInString(content)
	minDur := 1200 * time.Millisecond
	maxDur := 4000 * time.Millisecond
	if isColdChat {
		minDur = 2000 * time.Millisecond
		maxDur = 5000 * time.Millisecond
	}
	dur := time.Duration(runeLen*30) * time.Millisecond
	if dur < minDur {
		dur = minDur
	}
	if dur > maxDur {
		dur = maxDur
	}
	if n, err := rand.Int(rand.Reader, big.NewInt(800)); err == nil {
		dur += time.Duration(n.Int64()) * time.Millisecond
	}
	return dur
}

func (w *WhatsAppServiceImpl) simulateTyping(ctx context.Context, recipient string, content string, isColdChat bool, skipTyping bool) {
	if !w.autoTyping || skipTyping || recipient == "status@broadcast" {
		return
	}
	if err := w.client.SendChatPresence(ctx, recipient, "composing"); err != nil {
		log.Printf("[ANTIBAN] Warn: composing presence failed for %s: %v", recipient, err)
		return
	}
	wait := computeTypingDuration(content, isColdChat)
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
	_ = w.client.SendChatPresence(ctx, recipient, "paused")
}

func (w *WhatsAppServiceImpl) checkColdChatGate(ctx context.Context, recipient string) (bool, error) {
	if !isDirectChatJID(recipient) {
		return false, nil
	}
	hasInbound, err := w.store.HasPriorInbound(ctx, recipient)
	if err != nil {
		log.Printf("[ANTIBAN] Warn: HasPriorInbound check failed for %s: %v", recipient, err)
		return false, nil
	}
	if hasInbound {
		return false, nil
	}

	now := time.Now()
	hourlyUsed, err := w.store.CountOutboundColdChats(ctx, now.Add(-1*time.Hour))
	if err != nil {
		log.Printf("[ANTIBAN] Warn: CountOutboundColdChats(1h) failed: %v", err)
		return true, nil
	}
	dailyUsed, err := w.store.CountOutboundColdChats(ctx, now.Add(-24*time.Hour))
	if err != nil {
		log.Printf("[ANTIBAN] Warn: CountOutboundColdChats(24h) failed: %v", err)
		return true, nil
	}

	if err := w.guard.CheckColdChatPermit(hourlyUsed, dailyUsed); err != nil {
		return true, err
	}
	return true, nil
}

func (w *WhatsAppServiceImpl) SendText(ctx context.Context, msg domain.TextMessage) (string, error) {
	if !w.client.IsConnected() {
		return "", domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return "", domain.ErrNotLoggedIn
	}

	if msg.Recipient == "" || msg.Content == "" {
		return "", domain.ErrInvalidRecipient
	}

	// 1. Check cold-chat rolling 1h/24h limits for direct chats without prior inbound history
	isColdChat, err := w.checkColdChatGate(ctx, msg.Recipient)
	if err != nil {
		return "", err
	}

	// 2. Anti-ban rate limit, burst window, restriction kill-switch, and jitter delay
	if err := w.guard.WaitSendPermit(ctx, msg.Recipient); err != nil {
		return "", err
	}

	// 3. Humanized typing signal (composing -> proportional delay + jitter -> paused)
	w.simulateTyping(ctx, msg.Recipient, msg.Content, isColdChat, msg.SkipTyping)

	mentions := msg.MentionedJIDs
	if len(mentions) == 0 && len(msg.Mentions) > 0 {
		mentions = msg.Mentions
	}

	// 4. Transmit via client
	msgID, err := w.client.SendTextMessage(ctx, msg.Recipient, msg.Content, msg.ReplyToID, mentions)
	if err != nil {
		if isRestrictionError(err) {
			w.guard.SetRestricted(time.Now().Add(24*time.Hour), err.Error())
			return "", fmt.Errorf("%w: %v", domain.ErrAccountRestricted, err)
		}
		return "", fmt.Errorf("failed to dispatch text message: %w", err)
	}

	// 5. Update anti-ban counters
	w.guard.RecordMessageSent(msg.Recipient)

	// 6. Save to durable store for history and backup
	_ = w.store.SaveMessage(ctx, domain.ChatMessage{
		ID:        msgID,
		ChatJID:   msg.Recipient,
		SenderJID: w.client.GetDeviceJID(),
		Timestamp: time.Now(),
		IsFromMe:  true,
		Text:      msg.Content,
	})

	return msgID, nil
}

func (w *WhatsAppServiceImpl) SendMedia(ctx context.Context, msg domain.MediaMessage) (string, error) {
	if !w.client.IsConnected() {
		return "", domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return "", domain.ErrNotLoggedIn
	}

	if msg.Recipient == "" || len(msg.Data) == 0 {
		return "", domain.ErrInvalidRecipient
	}

	// Enrich audio/voice metadata if missing (SOLID: delegates to audio processor port)
	if (msg.Type == domain.MediaTypeAudio || msg.Type == domain.MediaTypeVoice) && w.audioProc != nil {
		if msg.Seconds == 0 || len(msg.Waveform) == 0 {
			meta, err := w.audioProc.ProcessAudio(ctx, msg.Data, msg.MimeType)
			if err == nil {
				if msg.Seconds == 0 {
					msg.Seconds = meta.DurationSeconds
				}
				if len(msg.Waveform) == 0 {
					msg.Waveform = meta.Waveform
				}
			}
		}
		if msg.Type == domain.MediaTypeVoice {
			msg.PTT = true
			if !strings.Contains(strings.ToLower(msg.MimeType), "opus") {
				msg.MimeType = "audio/ogg; codecs=opus"
			}
		}
	}

	// Cold-chat gate & anti-ban throttling
	if _, err := w.checkColdChatGate(ctx, msg.Recipient); err != nil {
		return "", err
	}
	if err := w.guard.WaitSendPermit(ctx, msg.Recipient); err != nil {
		return "", err
	}

	msgID, err := w.client.SendMediaMessage(ctx, msg.Recipient, msg)
	if err != nil {
		if isRestrictionError(err) {
			w.guard.SetRestricted(time.Now().Add(24*time.Hour), err.Error())
			return "", fmt.Errorf("%w: %v", domain.ErrAccountRestricted, err)
		}
		return "", fmt.Errorf("failed to dispatch media message: %w", err)
	}

	w.guard.RecordMessageSent(msg.Recipient)

	_ = w.store.SaveMessage(ctx, domain.ChatMessage{
		ID:        msgID,
		ChatJID:   msg.Recipient,
		SenderJID: w.client.GetDeviceJID(),
		Timestamp: time.Now(),
		IsFromMe:  true,
		Text:      msg.Caption,
		MediaType: string(msg.Type),
		HasMedia:  true,
	})

	return msgID, nil
}

func (w *WhatsAppServiceImpl) ListGroups(ctx context.Context) ([]domain.GroupInfo, error) {
	if !w.client.IsConnected() {
		return nil, domain.ErrNotConnected
	}
	return w.client.GetJoinedGroups(ctx)
}

func (w *WhatsAppServiceImpl) GetGroupInfo(ctx context.Context, groupJID string) (domain.GroupInfo, error) {
	if !w.client.IsConnected() {
		return domain.GroupInfo{}, domain.ErrNotConnected
	}
	return w.client.GetGroupInfo(ctx, groupJID)
}

func (w *WhatsAppServiceImpl) DownloadMedia(ctx context.Context, info domain.MediaDownloadInfo) ([]byte, string, error) {
	if !w.client.IsConnected() {
		return nil, "", domain.ErrNotConnected
	}
	data, err := w.client.DownloadMedia(ctx, info)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", domain.ErrMediaDownloadFailed, err)
	}
	mime := info.MimeType
	if mime == "" {
		mime = "application/octet-stream"
	}
	return data, mime, nil
}

func (w *WhatsAppServiceImpl) DownloadMediaByID(ctx context.Context, id string) ([]byte, string, string, error) {
	msg, err := w.store.GetMessageByID(ctx, id)
	if err != nil {
		return nil, "", "", fmt.Errorf("database query error: %w", err)
	}
	if msg == nil {
		return nil, "", "", domain.ErrMessageNotFound
	}
	if !msg.HasMedia || msg.MediaInfo == nil {
		return nil, "", "", fmt.Errorf("message %s does not contain downloadable media", id)
	}

	data, mime, err := w.DownloadMedia(ctx, *msg.MediaInfo)
	if err != nil {
		return nil, "", "", err
	}

	filename := msg.MediaInfo.Filename
	if filename == "" {
		ext := "bin"
		switch mime {
		case "image/jpeg":
			ext = "jpg"
		case "image/png":
			ext = "png"
		case "image/webp":
			ext = "webp"
		case "application/pdf":
			ext = "pdf"
		case "audio/ogg", "audio/ogg; codecs=opus":
			ext = "ogg"
		case "video/mp4":
			ext = "mp4"
		}
		filename = fmt.Sprintf("%s.%s", id, ext)
	}

	return data, mime, filename, nil
}

func (w *WhatsAppServiceImpl) GetRecentMessages(ctx context.Context, chatJID string, limit int) ([]domain.ChatMessage, error) {
	return w.store.GetMessages(ctx, chatJID, limit)
}

func (w *WhatsAppServiceImpl) GetAllRecentMessages(ctx context.Context, limit int) ([]domain.ChatMessage, error) {
	return w.store.GetAllMessages(ctx, limit)
}

func (w *WhatsAppServiceImpl) SendChatPresence(ctx context.Context, to string, state string) error {
	if !w.client.IsConnected() {
		return domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return domain.ErrNotLoggedIn
	}
	return w.client.SendChatPresence(ctx, to, state)
}

func (w *WhatsAppServiceImpl) GetAntiBanStats() map[string]interface{} {
	return w.guard.GetWarmupStats()
}

func (w *WhatsAppServiceImpl) GetProfilePicture(ctx context.Context, jid string, preview bool) (*domain.ProfilePictureResult, error) {
	if !w.client.IsConnected() {
		return nil, domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return nil, domain.ErrNotLoggedIn
	}
	return w.client.GetProfilePicture(ctx, jid, preview)
}

func (w *WhatsAppServiceImpl) SetProfilePicture(ctx context.Context, jid string, avatar []byte) (string, error) {
	if !w.client.IsConnected() {
		return "", domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return "", domain.ErrNotLoggedIn
	}
	return w.client.SetProfilePicture(ctx, jid, avatar)
}

func (w *WhatsAppServiceImpl) SetStatusMessage(ctx context.Context, status string) error {
	if !w.client.IsConnected() {
		return domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return domain.ErrNotLoggedIn
	}
	return w.client.SetStatusMessage(ctx, status)
}

func (w *WhatsAppServiceImpl) SendStatusBroadcast(ctx context.Context, status domain.StatusBroadcastMessage) (string, error) {
	if !w.client.IsConnected() {
		return "", domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return "", domain.ErrNotLoggedIn
	}
	msgID, err := w.client.SendStatusBroadcast(ctx, status)
	if err != nil {
		return "", err
	}

	text := status.Text
	if text == "" {
		text = status.Caption
	}
	_ = w.store.SaveMessage(ctx, domain.ChatMessage{
		ID:        msgID,
		ChatJID:   "status@broadcast",
		SenderJID: w.client.GetDeviceJID(),
		Timestamp: time.Now(),
		IsFromMe:  true,
		Text:      text,
		MediaType: string(status.Type),
		HasMedia:  status.Type == domain.MediaTypeImage || status.Type == domain.MediaTypeVideo,
	})

	return msgID, nil
}

func (w *WhatsAppServiceImpl) RevokeMessage(ctx context.Context, chatJID string, messageID string) error {
	if !w.client.IsConnected() {
		return domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return domain.ErrNotLoggedIn
	}
	if messageID == "" {
		return fmt.Errorf("message_id is required for revocation")
	}
	return w.client.RevokeMessage(ctx, chatJID, messageID)
}

func (w *WhatsAppServiceImpl) CheckNumbers(ctx context.Context, phones []string) ([]domain.NumberCheckResult, error) {
	if !w.client.IsConnected() {
		return nil, domain.ErrNotConnected
	}
	if !w.client.IsLoggedIn() {
		return nil, domain.ErrNotLoggedIn
	}
	if len(phones) == 0 {
		return nil, fmt.Errorf("phones list cannot be empty")
	}
	return w.client.CheckNumbers(ctx, phones)
}

func (w *WhatsAppServiceImpl) GetMessageStatus(ctx context.Context, messageID string) (*domain.MessageStatusResult, error) {
	if messageID == "" {
		return nil, fmt.Errorf("message_id is required")
	}
	msg, err := w.store.GetMessageByID(ctx, messageID)
	if err != nil {
		return nil, err
	}
	if msg == nil {
		return nil, domain.ErrMessageNotFound
	}
	status := msg.DeliveryStatus
	if status == "" && msg.IsFromMe {
		status = "sent"
	}
	return &domain.MessageStatusResult{
		MessageID:      msg.ID,
		ChatJID:        msg.ChatJID,
		IsFromMe:       msg.IsFromMe,
		Timestamp:      msg.Timestamp,
		DeliveryStatus: status,
		DeliveredAt:    msg.DeliveredAt,
		ReadAt:         msg.ReadAt,
	}, nil
}

