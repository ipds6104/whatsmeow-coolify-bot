package whatsmeow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/ports"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/service"
)

type WebhookDeliveryLog struct {
	Timestamp  time.Time `json:"timestamp"`
	MessageID  string    `json:"message_id"`
	ChatJID    string    `json:"chat_jid"`
	SenderJID  string    `json:"sender_jid"`
	Text       string    `json:"text"`
	Status     int       `json:"status"`
	Error      string    `json:"error,omitempty"`
	DurationMs int64     `json:"duration_ms"`
}

type EventTraceLog struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Summary   string    `json:"summary"`
}

type PendingWebhook struct {
	ID         string    `json:"id"`
	Payload    []byte    `json:"-"`
	ChatJID    string    `json:"chat_jid"`
	SenderJID  string    `json:"sender_jid"`
	Text       string    `json:"text"`
	EnqueuedAt time.Time `json:"enqueued_at"`
	Attempts   int       `json:"attempts"`
	NextRetry  time.Time `json:"next_retry"`
	LastError  string    `json:"last_error"`
}

type EventHandler struct {
	sessionService *service.SessionServiceImpl
	notifier       ports.NotifierPort
	store          ports.SessionStorePort
	webhookURL     string
	webhookRole    string
	httpClient     *http.Client

	mu               sync.RWMutex
	recentDeliveries []WebhookDeliveryLog
	recentEvents     []EventTraceLog

	retryMu         sync.Mutex
	retryQueue      []*PendingWebhook
	deadLetterQueue []*PendingWebhook
	retryNotify      chan struct{}
	stopRetry        chan struct{}
	onClientOutdated func(context.Context)
	onConnected      func(context.Context)
	onDisconnected   func()
}

func (h *EventHandler) SetOnClientOutdated(fn func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onClientOutdated = fn
}

func (h *EventHandler) SetOnConnected(fn func(context.Context)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onConnected = fn
}

func (h *EventHandler) SetOnDisconnected(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onDisconnected = fn
}

func NewEventHandler(
	sessionService *service.SessionServiceImpl,
	notifier ports.NotifierPort,
	store ports.SessionStorePort,
	webhookURL string,
	webhookRole string,
) *EventHandler {
	if webhookRole == "" {
		webhookRole = "primary_bot"
	}
	h := &EventHandler{
		sessionService:   sessionService,
		notifier:         notifier,
		store:            store,
		webhookURL:       webhookURL,
		webhookRole:      webhookRole,
		httpClient:       &http.Client{Timeout: 15 * time.Second},
		recentDeliveries: make([]WebhookDeliveryLog, 0, 30),
		recentEvents:     make([]EventTraceLog, 0, 30),
		retryQueue:       make([]*PendingWebhook, 0, 100),
		deadLetterQueue:  make([]*PendingWebhook, 0, 50),
		retryNotify:      make(chan struct{}, 1),
		stopRetry:        make(chan struct{}),
	}
	go h.startRetryWorker()
	return h
}

func (h *EventHandler) Stop() {
	select {
	case <-h.stopRetry:
		// already closed
	default:
		close(h.stopRetry)
	}
}

func (h *EventHandler) recordEvent(evtType, summary string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.recentEvents) >= 30 {
		h.recentEvents = h.recentEvents[1:]
	}
	h.recentEvents = append(h.recentEvents, EventTraceLog{
		Timestamp: time.Now(),
		Type:      evtType,
		Summary:   summary,
	})
}

func (h *EventHandler) recordDelivery(dl WebhookDeliveryLog) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.recentDeliveries) >= 30 {
		h.recentDeliveries = h.recentDeliveries[1:]
	}
	h.recentDeliveries = append(h.recentDeliveries, dl)
}

func (h *EventHandler) GetDiagnostics() map[string]interface{} {
	h.mu.RLock()
	deliveriesCopy := make([]WebhookDeliveryLog, len(h.recentDeliveries))
	copy(deliveriesCopy, h.recentDeliveries)

	eventsCopy := make([]EventTraceLog, len(h.recentEvents))
	copy(eventsCopy, h.recentEvents)
	h.mu.RUnlock()

	h.retryMu.Lock()
	pendingCount := len(h.retryQueue)
	var queueSummary []map[string]interface{}
	limit := 10
	if pendingCount < limit {
		limit = pendingCount
	}
	for i := 0; i < limit; i++ {
		item := h.retryQueue[i]
		queueSummary = append(queueSummary, map[string]interface{}{
			"id":          item.ID,
			"chat_jid":    item.ChatJID,
			"sender_jid":  item.SenderJID,
			"text":        item.Text,
			"enqueued_at": item.EnqueuedAt,
			"attempts":    item.Attempts,
			"next_retry":  item.NextRetry,
			"last_error":  item.LastError,
		})
	}

	dlqCount := len(h.deadLetterQueue)
	var dlqSummary []map[string]interface{}
	dlqLimit := 10
	if dlqCount < dlqLimit {
		dlqLimit = dlqCount
	}
	for i := 0; i < dlqLimit; i++ {
		item := h.deadLetterQueue[i]
		dlqSummary = append(dlqSummary, map[string]interface{}{
			"id":          item.ID,
			"chat_jid":    item.ChatJID,
			"sender_jid":  item.SenderJID,
			"text":        item.Text,
			"enqueued_at": item.EnqueuedAt,
			"attempts":    item.Attempts,
			"last_error":  item.LastError,
		})
	}
	h.retryMu.Unlock()

	return map[string]interface{}{
		"webhook_url":         h.webhookURL,
		"webhook_role":        h.webhookRole,
		"pending_retry_count": pendingCount,
		"pending_retry_queue": queueSummary,
		"dead_letter_count":   dlqCount,
		"dead_letter_queue":   dlqSummary,
		"recent_deliveries":   deliveriesCopy,
		"recent_events":       eventsCopy,
	}
}

func (h *EventHandler) HandleEvent(rawEvt interface{}) {
	ctx := context.Background()

	switch evt := rawEvt.(type) {
	case *events.Connected:
		log.Println("[WHATSMEOW] Terhubung ke WhatsApp server")
		h.sessionService.UpdateLastSeen()
		h.recordEvent("Connected", "Terhubung ke WhatsApp server")
		h.mu.RLock()
		onConnected := h.onConnected
		h.mu.RUnlock()
		if onConnected != nil {
			go onConnected(ctx)
		}
		_ = h.notifier.Notify(ctx, ":white_check_mark: **WhatsApp tersambung.** Layanan REST API siap menerima permintaan.")

	case *events.Disconnected:
		log.Println("[WHATSMEOW] Koneksi WhatsApp terputus sementara (wifi/jaringan). Supervisor akan reconnect.")
		h.recordEvent("Disconnected", "Koneksi WhatsApp terputus sementara")
		h.mu.RLock()
		onDisconnected := h.onDisconnected
		h.mu.RUnlock()
		if onDisconnected != nil {
			onDisconnected()
		}

	case *events.ClientOutdated:
		log.Println("[WHATSMEOW] Server WhatsApp menolak koneksi (405 ClientOutdated). Menyinkronkan WAVersion terbaru...")
		h.recordEvent("ClientOutdated", "405 ClientOutdated - refreshing WAVersion")
		h.mu.RLock()
		onOutdated := h.onClientOutdated
		h.mu.RUnlock()
		if onOutdated != nil {
			go onOutdated(ctx)
		}
		_ = h.notifier.Notify(ctx, ":warning: **WhatsApp ClientOutdated (405)** terdeteksi. Menyinkronkan versi WhatsApp Web terbaru secara otomatis sebelum reconnect...")

	case *events.LoggedOut:
		reasonStr := fmt.Sprintf("%v", evt.Reason)
		log.Printf("[WHATSMEOW] LOGOUT PAKSA terdeteksi dari WhatsApp! Alasan: %s", reasonStr)
		h.recordEvent("LoggedOut", reasonStr)
		h.sessionService.TriggerLoggedOut(reasonStr)

	case *events.PairSuccess:
		log.Printf("[WHATSMEOW] Pairing berhasil untuk device %s", evt.ID.String())
		h.sessionService.UpdateLastSeen()
		h.recordEvent("PairSuccess", evt.ID.String())
		_ = h.notifier.Notify(ctx, fmt.Sprintf(":tada: **Pairing berhasil!** Device `%s` aktif kembali.", evt.ID.String()))

	case *events.QR:
		if len(evt.Codes) > 0 {
			log.Printf("[WHATSMEOW] QR Code diterima dari WhatsApp server (panjang string: %d)", len(evt.Codes[0]))
			h.recordEvent("QR", fmt.Sprintf("QR code received len=%d", len(evt.Codes[0])))
			h.sessionService.SetQRCode(evt.Codes[0])
		}

	case *events.Message:
		h.sessionService.UpdateLastSeen()
		h.recordEvent("Message", fmt.Sprintf("ID=%s Chat=%s FromMe=%v", evt.Info.ID, evt.Info.Chat.String(), evt.Info.IsFromMe))
		h.handleIncomingMessage(ctx, evt)

	case *events.Receipt:
		h.sessionService.UpdateLastSeen()
		h.recordEvent("Receipt", fmt.Sprintf("Type=%s Chat=%s Count=%d", evt.Type, evt.Chat.String(), len(evt.MessageIDs)))
		if h.store != nil {
			receiptType := string(evt.Type)
			chatJID := evt.Chat.String()
			for _, msgID := range evt.MessageIDs {
				if err := h.store.UpdateMessageReceipt(ctx, string(msgID), chatJID, receiptType, evt.Timestamp); err != nil {
					log.Printf("[RECEIPT] Failed updating receipt for %s (%s): %v", msgID, receiptType, err)
				}
			}
		}
	}
}

// unwrapMessage recursively unwraps modern WhatsApp nested wrappers such as ViewOnce, Ephemeral, and DocumentWithCaption.
func unwrapMessage(msg *waE2E.Message) *waE2E.Message {
	if msg == nil {
		return nil
	}
	if v1 := msg.GetViewOnceMessage(); v1 != nil && v1.GetMessage() != nil {
		return unwrapMessage(v1.GetMessage())
	}
	if v2 := msg.GetViewOnceMessageV2(); v2 != nil && v2.GetMessage() != nil {
		return unwrapMessage(v2.GetMessage())
	}
	if v2Ext := msg.GetViewOnceMessageV2Extension(); v2Ext != nil && v2Ext.GetMessage() != nil {
		return unwrapMessage(v2Ext.GetMessage())
	}
	if ephem := msg.GetEphemeralMessage(); ephem != nil && ephem.GetMessage() != nil {
		return unwrapMessage(ephem.GetMessage())
	}
	if docCap := msg.GetDocumentWithCaptionMessage(); docCap != nil && docCap.GetMessage() != nil {
		return unwrapMessage(docCap.GetMessage())
	}
	return msg
}

// extractPhoneFromVCard parses canonical phone number from a vCard text payload.
func extractPhoneFromVCard(vcard string) string {
	for _, line := range strings.Split(vcard, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToUpper(line), "TEL") {
			parts := strings.Split(line, ":")
			if len(parts) >= 2 {
				return strings.TrimSpace(parts[len(parts)-1])
			}
		}
	}
	return ""
}

func (h *EventHandler) handleIncomingMessage(ctx context.Context, evt *events.Message) {
	if evt == nil || evt.Message == nil {
		return
	}

	rawMsg := unwrapMessage(evt.Message)
	if rawMsg == nil {
		return
	}

	msgID := evt.Info.ID
	chatJID := evt.Info.Chat.ToNonAD().String()
	senderJID := evt.Info.Sender.ToNonAD().String()
	senderName := evt.Info.PushName
	timestamp := evt.Info.Timestamp
	isFromMe := evt.Info.IsFromMe

	// Handle modern WhatsApp LID resolution for 1-on-1 chats:
	// If the chat or sender is using LID format, and SenderAlt contains a canonical phone number,
	// normalize chatJID and senderJID so downstream systems can identify and route to the phone number.
	var senderAlt string
	if !evt.Info.SenderAlt.IsEmpty() {
		senderAlt = evt.Info.SenderAlt.ToNonAD().String()
	}

	if (evt.Info.Chat.Server == "lid" || evt.Info.Sender.Server == "lid") && senderAlt != "" && !evt.Info.IsGroup {
		log.Printf("[EVENT_HANDLER] Resolving LID addressing to canonical phone JID: %s (LID was %s)", senderAlt, chatJID)
		chatJID = senderAlt
		senderJID = senderAlt
	}

	var text string
	var mediaType string
	var hasMedia bool
	var mediaInfo *domain.MediaDownloadInfo
	var ctxInfo *waE2E.ContextInfo

	if conv := rawMsg.GetConversation(); conv != "" {
		text = conv
	} else if ext := rawMsg.GetExtendedTextMessage(); ext != nil {
		text = ext.GetText()
		ctxInfo = ext.GetContextInfo()
	} else if img := rawMsg.GetImageMessage(); img != nil {
		text = img.GetCaption()
		ctxInfo = img.GetContextInfo()
		mediaType = string(domain.MediaTypeImage)
		hasMedia = true
		mediaInfo = &domain.MediaDownloadInfo{
			DirectPath:  img.GetDirectPath(),
			EncFileHash: hex.EncodeToString(img.GetFileEncSHA256()),
			FileSha256:  hex.EncodeToString(img.GetFileSHA256()),
			MediaKey:    hex.EncodeToString(img.GetMediaKey()),
			FileLength:  img.GetFileLength(),
			MimeType:    img.GetMimetype(),
			MediaType:   mediaType,
		}
	} else if vid := rawMsg.GetVideoMessage(); vid != nil {
		text = vid.GetCaption()
		ctxInfo = vid.GetContextInfo()
		mediaType = string(domain.MediaTypeVideo)
		hasMedia = true
		mediaInfo = &domain.MediaDownloadInfo{
			DirectPath:  vid.GetDirectPath(),
			EncFileHash: hex.EncodeToString(vid.GetFileEncSHA256()),
			FileSha256:  hex.EncodeToString(vid.GetFileSHA256()),
			MediaKey:    hex.EncodeToString(vid.GetMediaKey()),
			FileLength:  vid.GetFileLength(),
			MimeType:    vid.GetMimetype(),
			MediaType:   mediaType,
		}
	} else if aud := rawMsg.GetAudioMessage(); aud != nil {
		ctxInfo = aud.GetContextInfo()
		mediaType = string(domain.MediaTypeAudio)
		hasMedia = true
		mediaInfo = &domain.MediaDownloadInfo{
			DirectPath:  aud.GetDirectPath(),
			EncFileHash: hex.EncodeToString(aud.GetFileEncSHA256()),
			FileSha256:  hex.EncodeToString(aud.GetFileSHA256()),
			MediaKey:    hex.EncodeToString(aud.GetMediaKey()),
			FileLength:  aud.GetFileLength(),
			MimeType:    aud.GetMimetype(),
			MediaType:   mediaType,
		}
	} else if doc := rawMsg.GetDocumentMessage(); doc != nil {
		text = doc.GetCaption()
		ctxInfo = doc.GetContextInfo()
		mediaType = string(domain.MediaTypeDocument)
		hasMedia = true
		filename := doc.GetFileName()
		if filename == "" {
			filename = doc.GetTitle()
		}
		mediaInfo = &domain.MediaDownloadInfo{
			DirectPath:  doc.GetDirectPath(),
			EncFileHash: hex.EncodeToString(doc.GetFileEncSHA256()),
			FileSha256:  hex.EncodeToString(doc.GetFileSHA256()),
			MediaKey:    hex.EncodeToString(doc.GetMediaKey()),
			FileLength:  doc.GetFileLength(),
			MimeType:    doc.GetMimetype(),
			MediaType:   mediaType,
			Filename:    filename,
		}
	} else if stk := rawMsg.GetStickerMessage(); stk != nil {
		ctxInfo = stk.GetContextInfo()
		mediaType = "sticker"
		hasMedia = true
	} else if contact := rawMsg.GetContactMessage(); contact != nil {
		displayName := contact.GetDisplayName()
		vcard := contact.GetVcard()
		phone := extractPhoneFromVCard(vcard)
		if phone != "" {
			text = fmt.Sprintf("[Kontak: %s (%s)]", displayName, phone)
		} else {
			text = fmt.Sprintf("[Kontak: %s]", displayName)
		}
		if vcard != "" {
			text += "\n" + vcard
		}
		ctxInfo = contact.GetContextInfo()
	} else if contacts := rawMsg.GetContactsArrayMessage(); contacts != nil {
		displayName := contacts.GetDisplayName()
		var lines []string
		lines = append(lines, fmt.Sprintf("[Daftar Kontak: %s]", displayName))
		for _, c := range contacts.GetContacts() {
			cName := c.GetDisplayName()
			cPhone := extractPhoneFromVCard(c.GetVcard())
			if cPhone != "" {
				lines = append(lines, fmt.Sprintf("• %s: %s", cName, cPhone))
			} else {
				lines = append(lines, fmt.Sprintf("• %s", cName))
			}
		}
		text = strings.Join(lines, "\n")
		ctxInfo = contacts.GetContextInfo()
	} else if loc := rawMsg.GetLocationMessage(); loc != nil {
		lat := loc.GetDegreesLatitude()
		lon := loc.GetDegreesLongitude()
		name := loc.GetName()
		addr := loc.GetAddress()
		var desc []string
		if name != "" {
			desc = append(desc, name)
		}
		if addr != "" {
			desc = append(desc, addr)
		}
		locInfo := strings.Join(desc, ", ")
		if locInfo != "" {
			text = fmt.Sprintf("[Lokasi: %s] https://maps.google.com/?q=%f,%f", locInfo, lat, lon)
		} else {
			text = fmt.Sprintf("[Lokasi] https://maps.google.com/?q=%f,%f", lat, lon)
		}
		if loc.GetComment() != "" {
			text += "\n" + loc.GetComment()
		}
		ctxInfo = loc.GetContextInfo()
	} else if liveLoc := rawMsg.GetLiveLocationMessage(); liveLoc != nil {
		lat := liveLoc.GetDegreesLatitude()
		lon := liveLoc.GetDegreesLongitude()
		text = fmt.Sprintf("[Live Location] https://maps.google.com/?q=%f,%f", lat, lon)
		if liveLoc.GetCaption() != "" {
			text += "\n" + liveLoc.GetCaption()
		}
		ctxInfo = liveLoc.GetContextInfo()
	} else if poll := rawMsg.GetPollCreationMessage(); poll != nil {
		name := poll.GetName()
		var opts []string
		for _, opt := range poll.GetOptions() {
			opts = append(opts, "• "+opt.GetOptionName())
		}
		text = fmt.Sprintf("[Polling: %s]\n%s", name, strings.Join(opts, "\n"))
		ctxInfo = poll.GetContextInfo()
	} else if pollV2 := rawMsg.GetPollCreationMessageV2(); pollV2 != nil {
		name := pollV2.GetName()
		var opts []string
		for _, opt := range pollV2.GetOptions() {
			opts = append(opts, "• "+opt.GetOptionName())
		}
		text = fmt.Sprintf("[Polling: %s]\n%s", name, strings.Join(opts, "\n"))
		ctxInfo = pollV2.GetContextInfo()
	} else if pollV3 := rawMsg.GetPollCreationMessageV3(); pollV3 != nil {
		name := pollV3.GetName()
		var opts []string
		for _, opt := range pollV3.GetOptions() {
			opts = append(opts, "• "+opt.GetOptionName())
		}
		text = fmt.Sprintf("[Polling: %s]\n%s", name, strings.Join(opts, "\n"))
		ctxInfo = pollV3.GetContextInfo()
	}

	// Extract Quoted Message & Mention metadata from ContextInfo
	var quotedPayload map[string]interface{}
	var mentionedJIDs []string

	if ctxInfo != nil {
		mentionedJIDs = ctxInfo.GetMentionedJID()

		stanzaID := ctxInfo.GetStanzaID()
		participant := ctxInfo.GetParticipant()
		if participant != "" {
			if parsed, err := types.ParseJID(participant); err == nil {
				participant = parsed.ToNonAD().String()
			}
		}

		var quotedText string
		if qMsg := unwrapMessage(ctxInfo.GetQuotedMessage()); qMsg != nil {
			if qConv := qMsg.GetConversation(); qConv != "" {
				quotedText = qConv
			} else if qExt := qMsg.GetExtendedTextMessage(); qExt != nil {
				quotedText = qExt.GetText()
			} else if qImg := qMsg.GetImageMessage(); qImg != nil {
				quotedText = qImg.GetCaption()
				if quotedText == "" {
					quotedText = "[Foto]"
				}
			} else if qVid := qMsg.GetVideoMessage(); qVid != nil {
				quotedText = qVid.GetCaption()
				if quotedText == "" {
					quotedText = "[Video]"
				}
			} else if qDoc := qMsg.GetDocumentMessage(); qDoc != nil {
				quotedText = qDoc.GetCaption()
				if quotedText == "" {
					quotedText = "[Dokumen]"
				}
			} else if qAud := qMsg.GetAudioMessage(); qAud != nil {
				quotedText = "[Audio/Voice Note]"
			} else if qStk := qMsg.GetStickerMessage(); qStk != nil {
				quotedText = "[Stiker]"
			} else if qContact := qMsg.GetContactMessage(); qContact != nil {
				qPhone := extractPhoneFromVCard(qContact.GetVcard())
				if qPhone != "" {
					quotedText = fmt.Sprintf("[Kontak: %s (%s)]", qContact.GetDisplayName(), qPhone)
				} else {
					quotedText = fmt.Sprintf("[Kontak: %s]", qContact.GetDisplayName())
				}
			} else if qContacts := qMsg.GetContactsArrayMessage(); qContacts != nil {
				quotedText = fmt.Sprintf("[Daftar Kontak: %s]", qContacts.GetDisplayName())
			} else if qLoc := qMsg.GetLocationMessage(); qLoc != nil {
				quotedText = fmt.Sprintf("[Lokasi: %s]", qLoc.GetName())
			} else if qPoll := qMsg.GetPollCreationMessage(); qPoll != nil {
				quotedText = fmt.Sprintf("[Polling: %s]", qPoll.GetName())
			}
		}

		if stanzaID != "" || quotedText != "" {
			quotedPayload = map[string]interface{}{
				"id":          stanzaID,
				"message_id":  stanzaID,
				"participant": participant,
				"sender":      participant,
				"sender_jid":  participant,
				"text":        quotedText,
				"body":        quotedText,
			}
			log.Printf("[EVENT_HANDLER] Quoted message detected: ID=%s Sender=%s Text=%q", stanzaID, participant, quotedText)
		}
	}

	log.Printf("[EVENT_HANDLER] Incoming message ID=%s Chat=%s Sender=%s IsFromMe=%v Text=%q", msgID, chatJID, senderJID, isFromMe, text)

	var rawData map[string]interface{}
	if quotedPayload != nil || len(mentionedJIDs) > 0 {
		rawData = make(map[string]interface{})
		if quotedPayload != nil {
			rawData["quoted_message"] = quotedPayload
		}
		if len(mentionedJIDs) > 0 {
			rawData["mentioned_jids"] = mentionedJIDs
		}
	}

	chatMsg := domain.ChatMessage{
		ID:         msgID,
		ChatJID:    chatJID,
		SenderJID:  senderJID,
		SenderName: senderName,
		Timestamp:  timestamp,
		IsFromMe:   isFromMe,
		Text:       text,
		MediaType:  mediaType,
		HasMedia:   hasMedia,
		MediaInfo:  mediaInfo,
		RawData:    rawData,
	}

	if err := h.store.SaveMessage(ctx, chatMsg); err != nil {
		log.Printf("[EVENT_HANDLER] error saving message %s: %v", msgID, err)
	}

	if h.webhookURL == "" {
		log.Printf("[WEBHOOK] Forwarding skipped for message %s: WEBHOOK_URL is empty", msgID)
		return
	}

	if chatMsg.IsFromMe && h.webhookRole != "user_companion" {
		log.Printf("[WEBHOOK] Forwarding skipped for message %s: message was sent by bot itself (IsFromMe=true)", msgID)
		return
	}

	go h.forwardToWebhook(chatMsg, senderAlt, quotedPayload, mentionedJIDs)
}

func (h *EventHandler) forwardToWebhook(
	msg domain.ChatMessage,
	senderAlt string,
	quotedPayload map[string]interface{},
	mentionedJIDs []string,
) {
	start := time.Now()

	var mediaBase64 string
	if msg.HasMedia && msg.MediaInfo != nil && h.sessionService != nil {
		// CLAIM-CHECK PATTERN:
		// We only inline base64 if the media is small (<= 512 KB, e.g. quick photo snapshot/avatar).
		// For larger files or documents, base64 is omitted from the webhook payload.
		// Downstream systems stream it on-demand via GET /api/v1/media/{id}/download.
		if msg.MediaInfo.FileLength > 0 && msg.MediaInfo.FileLength <= 512*1024 {
			downloadCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			data, err := h.sessionService.DownloadMedia(downloadCtx, *msg.MediaInfo)
			cancel()
			if err == nil {
				mediaBase64 = base64.StdEncoding.EncodeToString(data)
			}
		}
	}

	effectiveText := msg.Text
	if strings.TrimSpace(effectiveText) == "" && msg.HasMedia {
		switch msg.MediaType {
		case "document":
			if msg.MediaInfo != nil && msg.MediaInfo.Filename != "" {
				effectiveText = fmt.Sprintf("[Dokumen terlampir: %s]", msg.MediaInfo.Filename)
			} else {
				effectiveText = "[Dokumen terlampir]"
			}
		case "video":
			effectiveText = "[Video terlampir]"
		case "audio":
			effectiveText = "[Audio terlampir]"
		default:
			effectiveText = "[Foto terlampir]"
		}
	}

	payload := map[string]interface{}{
		"id":           msg.ID,
		"message_id":   msg.ID,
		"chat_jid":     msg.ChatJID,
		"from":         msg.ChatJID,
		"sender_jid":   msg.SenderJID,
		"sender":       msg.SenderJID,
		"sender_name":  msg.SenderName,
		"push_name":    msg.SenderName,
		"text":         effectiveText,
		"body":         effectiveText,
		"timestamp":    msg.Timestamp.Unix(),
		"is_from_me":   msg.IsFromMe,
		"media_type":   msg.MediaType,
		"has_media":    msg.HasMedia,
		"session_role": h.webhookRole,
	}

	if msg.HasMedia && msg.MediaInfo != nil {
		downloadURL := fmt.Sprintf("/api/v1/media/%s/download", msg.ID)
		payload["download_url"] = downloadURL
		payload["media_url"] = downloadURL
		payload["media_info"] = msg.MediaInfo
		if msg.MediaInfo.MimeType != "" {
			payload["mime_type"] = msg.MediaInfo.MimeType
		}
		if msg.MediaInfo.Filename != "" {
			payload["filename"] = msg.MediaInfo.Filename
		}
		if msg.MediaInfo.FileLength > 0 {
			payload["file_length"] = msg.MediaInfo.FileLength
			payload["file_size"] = msg.MediaInfo.FileLength
		}
	}

	if mediaBase64 != "" {
		payload["media_base64"] = mediaBase64
	}

	if senderAlt != "" {
		payload["sender_alt"] = senderAlt
		payload["phone_number"] = senderAlt
	}

	if quotedPayload != nil {
		payload["quoted_message"] = quotedPayload
		payload["context_info"] = quotedPayload
	}

	if len(mentionedJIDs) > 0 {
		payload["mentioned_jids"] = mentionedJIDs
		payload["mentions"] = mentionedJIDs
	}

	// Extract bot device JID and LID to determine if the bot itself was explicitly mentioned
	var deviceJID, deviceLID string
	if h.sessionService != nil {
		deviceJID = h.sessionService.GetDeviceJID()
		deviceLID = h.sessionService.GetDeviceLID()
	}

	botJIDClean := ""
	if deviceJID != "" {
		botJIDClean = strings.Split(deviceJID, "@")[0]
		botJIDClean = strings.Split(botJIDClean, ":")[0]
	}
	botLIDClean := ""
	if deviceLID != "" {
		botLIDClean = strings.Split(deviceLID, "@")[0]
		botLIDClean = strings.Split(botLIDClean, ":")[0]
	}

	isBotMentioned := false
	for _, m := range mentionedJIDs {
		if (botJIDClean != "" && strings.Contains(m, botJIDClean)) || (botLIDClean != "" && strings.Contains(m, botLIDClean)) {
			isBotMentioned = true
			break
		}
	}
	if botLIDClean != "" && strings.Contains(msg.Text, "@"+botLIDClean) {
		isBotMentioned = true
	}

	if deviceJID != "" {
		payload["bot_jid"] = deviceJID
	}
	if deviceLID != "" {
		payload["bot_lid"] = deviceLID
	}
	payload["is_bot_mentioned"] = isBotMentioned

	body, err := json.Marshal(payload)
	if err != nil {
		log.Printf("[WEBHOOK] JSON serialization failed: %v", err)
		h.recordDelivery(WebhookDeliveryLog{
			Timestamp:  time.Now(),
			MessageID:  msg.ID,
			ChatJID:    msg.ChatJID,
			SenderJID:  msg.SenderJID,
			Text:       msg.Text,
			Error:      err.Error(),
			DurationMs: time.Since(start).Milliseconds(),
		})
		return
	}

	// Strict FIFO resilience: if there are already pending messages in the retry queue
	// (meaning Aina is updating or offline), append directly to preserve sequence.
	h.retryMu.Lock()
	if len(h.retryQueue) > 0 {
		h.enqueueRetryLocked(body, msg.ID, msg.ChatJID, msg.SenderJID, msg.Text, "prior items pending in retry queue")
		h.retryMu.Unlock()
		return
	}
	h.retryMu.Unlock()

	// Direct fast-path delivery
	success, statusCode, errMsg := h.deliverWebhookPayload(body, msg.ID, msg.ChatJID, msg.SenderJID, msg.Text, false)
	if !success {
		if isNonRetryableStatus(statusCode) {
			log.Printf("[WEBHOOK] Discarding message %s from %s: non-retryable client error (status %d: %s), skipping retry queue to avoid HoL blocking", msg.ID, msg.SenderJID, statusCode, errMsg)
			return
		}

		// Delivery failed (e.g. Aina is down, restarting, or redeploying). Enqueue for durable background retry.
		h.retryMu.Lock()
		h.enqueueRetryLocked(body, msg.ID, msg.ChatJID, msg.SenderJID, msg.Text, errMsg)
		h.retryMu.Unlock()
	}
}

func isNonRetryableStatus(status int) bool {
	// 4xx status codes are client errors (deterministic rejections).
	// Exception: 429 Too Many Requests, which should be retried after backoff.
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests
}

func (h *EventHandler) enqueueRetryLocked(body []byte, msgID, chatJID, senderJID, text, reason string) {
	if len(h.retryQueue) >= 500 {
		// Bounded memory queue: drop oldest message if capacity exceeded
		h.retryQueue = h.retryQueue[1:]
	}
	item := &PendingWebhook{
		ID:         msgID,
		Payload:    body,
		ChatJID:    chatJID,
		SenderJID:  senderJID,
		Text:       text,
		EnqueuedAt: time.Now(),
		Attempts:   1,
		NextRetry:  time.Now().Add(2 * time.Second),
		LastError:  reason,
	}
	h.retryQueue = append(h.retryQueue, item)
	log.Printf("[WEBHOOK-RETRY] Enqueued message %s from %s for background retry (queue len: %d, reason: %s)", msgID, senderJID, len(h.retryQueue), reason)

	select {
	case h.retryNotify <- struct{}{}:
	default:
	}
}

func (h *EventHandler) deliverWebhookPayload(body []byte, msgID, chatJID, senderJID, text string, isRetry bool) (bool, int, string) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.webhookURL, bytes.NewReader(body))
	if err != nil {
		errMsg := fmt.Sprintf("Failed constructing HTTP request: %v", err)
		h.recordDelivery(WebhookDeliveryLog{
			Timestamp:  time.Now(),
			MessageID:  msgID,
			ChatJID:    chatJID,
			SenderJID:  senderJID,
			Text:       text,
			Error:      errMsg,
			DurationMs: time.Since(start).Milliseconds(),
		})
		return false, 0, errMsg
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "whatsmeow-coolify-bot/1.1")

	resp, err := h.httpClient.Do(req)
	durationMs := time.Since(start).Milliseconds()

	if err != nil {
		errMsg := fmt.Sprintf("Network error: %v", err)
		log.Printf("[WEBHOOK] Delivery failed for message %s to %s: %v (took %dms)", msgID, h.webhookURL, err, durationMs)
		h.recordDelivery(WebhookDeliveryLog{
			Timestamp:  time.Now(),
			MessageID:  msgID,
			ChatJID:    chatJID,
			SenderJID:  senderJID,
			Text:       text,
			Error:      errMsg,
			DurationMs: durationMs,
		})
		return false, 0, errMsg
	}
	defer resp.Body.Close()

	h.recordDelivery(WebhookDeliveryLog{
		Timestamp:  time.Now(),
		MessageID:  msgID,
		ChatJID:    chatJID,
		SenderJID:  senderJID,
		Text:       text,
		Status:     resp.StatusCode,
		DurationMs: durationMs,
	})

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		prefix := "[WEBHOOK]"
		if isRetry {
			prefix = "[WEBHOOK-RETRY]"
		}
		log.Printf("%s Message %s from %s delivered successfully to %s (status %d, %dms)", prefix, msgID, senderJID, h.webhookURL, resp.StatusCode, durationMs)
		return true, resp.StatusCode, ""
	}

	// Self-healing check for HTTP 413 Payload Too Large:
	// If the receiver rejected the body due to size, check if the payload contains media_base64.
	// If so, strip the media_base64 and retry immediately once to preserve text and prevent queue stall!
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		var payload map[string]interface{}
		if unmarshalErr := json.Unmarshal(body, &payload); unmarshalErr == nil {
			if _, hasB64 := payload["media_base64"]; hasB64 {
				delete(payload, "media_base64")
				payload["media_base64_stripped"] = true
				payload["media_base64_stripped_reason"] = "receiver_413_payload_too_large"
				if strippedBody, marshalErr := json.Marshal(payload); marshalErr == nil {
					log.Printf("[WEBHOOK] Message %s received 413 Payload Too Large. Stripping media_base64 and immediately re-attempting delivery to preserve text/metadata...", msgID)
					return h.deliverWebhookPayload(strippedBody, msgID, chatJID, senderJID, text, isRetry)
				}
			}
		}
	}

	errMsg := fmt.Sprintf("Non-2xx HTTP status %d", resp.StatusCode)
	log.Printf("[WEBHOOK] Message %s to %s returned %s (%dms)", msgID, h.webhookURL, errMsg, durationMs)
	return false, resp.StatusCode, errMsg
}

func (h *EventHandler) startRetryWorker() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-h.stopRetry:
			return
		case <-h.retryNotify:
		case <-ticker.C:
		}

		h.processRetryQueue()
	}
}

func (h *EventHandler) processRetryQueue() {
	for {
		h.retryMu.Lock()
		if len(h.retryQueue) == 0 {
			h.retryMu.Unlock()
			return
		}

		item := h.retryQueue[0]
		now := time.Now()
		if now.Before(item.NextRetry) {
			h.retryMu.Unlock()
			return
		}
		h.retryMu.Unlock()

		// Attempt delivery
		success, statusCode, errMsg := h.deliverWebhookPayload(item.Payload, item.ID, item.ChatJID, item.SenderJID, item.Text, true)

		h.retryMu.Lock()
		if len(h.retryQueue) == 0 || h.retryQueue[0] != item {
			h.retryMu.Unlock()
			return
		}

		if success {
			log.Printf("[WEBHOOK-RETRY] Successfully delivered pending message %s to %s (attempt %d)", item.ID, h.webhookURL, item.Attempts)
			h.retryQueue = h.retryQueue[1:]
			h.retryMu.Unlock()
			continue
		} else {
			if isNonRetryableStatus(statusCode) {
				log.Printf("[WEBHOOK-RETRY] Dropping message %s due to non-retryable client error (status %d: %s) to prevent Head-of-Line blocking", item.ID, statusCode, errMsg)
				h.retryQueue = h.retryQueue[1:]
				h.retryMu.Unlock()
				continue
			}

			item.Attempts++
			item.LastError = errMsg
			if item.Attempts >= 5 {
				log.Printf("[WEBHOOK-DLQ] Moving message %s to dead-letter queue after %d failed attempts: %s", item.ID, item.Attempts, errMsg)
				h.deadLetterQueue = append(h.deadLetterQueue, item)
				if len(h.deadLetterQueue) > 50 {
					h.deadLetterQueue = h.deadLetterQueue[1:]
				}
				h.retryQueue = h.retryQueue[1:]
			} else {
				backoffSec := 1 << item.Attempts
				if backoffSec > 30 {
					backoffSec = 30
				}
				item.NextRetry = time.Now().Add(time.Duration(backoffSec) * time.Second)
				log.Printf("[WEBHOOK-RETRY] Message %s retry %d failed (%s), backing off %ds", item.ID, item.Attempts, errMsg, backoffSec)
			}
			h.retryMu.Unlock()
			return
		}
	}
}
