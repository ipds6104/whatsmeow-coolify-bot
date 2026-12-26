package rest

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/ports"
)

type MessageHandler struct {
	waService ports.WhatsAppService
}

func NewMessageHandler(waService ports.WhatsAppService) *MessageHandler {
	return &MessageHandler{waService: waService}
}

// SendText dispatches an anti-ban protected text message.
func (h *MessageHandler) SendText(w http.ResponseWriter, r *http.Request) {
	var msg domain.TextMessage
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	msgID, err := h.waService.SendText(r.Context(), msg)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, domain.ErrRateLimitExceeded) ||
			errors.Is(err, domain.ErrBurstLimitExceeded) ||
			errors.Is(err, domain.ErrWarmupCapReached) ||
			errors.Is(err, domain.ErrColdChatHourlyCapReached) ||
			errors.Is(err, domain.ErrColdChatDailyCapReached) ||
			errors.Is(err, domain.ErrAccountRestricted) {
			status = http.StatusTooManyRequests
		}
		WriteError(w, status, err.Error())
		return
	}

	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"message_id": msgID,
		"recipient":  msg.Recipient,
		"status":     "sent",
	})
}

// SendMedia handles sending images, documents, audio, or video files (via Base64 or multipart).
func (h *MessageHandler) SendMedia(w http.ResponseWriter, r *http.Request) {
	contentType := r.Header.Get("Content-Type")

	var msg domain.MediaMessage

	if strings.HasPrefix(contentType, "multipart/form-data") {
		err := r.ParseMultipartForm(50 << 20) // 50MB max
		if err != nil {
			WriteError(w, http.StatusBadRequest, "failed to parse multipart: "+err.Error())
			return
		}

		msg.Recipient = r.FormValue("recipient")
		msg.Caption = r.FormValue("caption")
		msg.Type = domain.MediaType(r.FormValue("type"))
		msg.ReplyToID = r.FormValue("reply_to_id")
		if secStr := r.FormValue("seconds"); secStr != "" {
			if s, err := strconv.ParseUint(secStr, 10, 32); err == nil {
				msg.Seconds = uint32(s)
			}
		}
		if pttStr := r.FormValue("ptt"); pttStr != "" {
			msg.PTT = pttStr == "true" || pttStr == "1"
		}

		file, header, err := r.FormFile("file")
		if err != nil {
			WriteError(w, http.StatusBadRequest, "file parameter is required: "+err.Error())
			return
		}
		defer file.Close()

		data, err := io.ReadAll(file)
		if err != nil {
			WriteError(w, http.StatusInternalServerError, "failed to read file: "+err.Error())
			return
		}

		msg.Data = data
		msg.FileName = header.Filename
		msg.MimeType = header.Header.Get("Content-Type")
	} else {
		// JSON with base64 data
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}

		if msg.DataB64 != "" {
			decoded, err := base64.StdEncoding.DecodeString(msg.DataB64)
			if err != nil {
				WriteError(w, http.StatusBadRequest, "invalid base64 in data_base64: "+err.Error())
				return
			}
			msg.Data = decoded
		}
	}

	if len(msg.Data) == 0 {
		WriteError(w, http.StatusBadRequest, "file data cannot be empty")
		return
	}

	msgID, err := h.waService.SendMedia(r.Context(), msg)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, domain.ErrRateLimitExceeded) ||
			errors.Is(err, domain.ErrBurstLimitExceeded) ||
			errors.Is(err, domain.ErrWarmupCapReached) ||
			errors.Is(err, domain.ErrColdChatHourlyCapReached) ||
			errors.Is(err, domain.ErrColdChatDailyCapReached) ||
			errors.Is(err, domain.ErrAccountRestricted) {
			status = http.StatusTooManyRequests
		}
		WriteError(w, status, err.Error())
		return
	}

	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"message_id": msgID,
		"recipient":  msg.Recipient,
		"type":       msg.Type,
		"status":     "sent",
	})
}

// DownloadMedia downloads and decrypts a media file from WhatsApp CDN using media keys.
func (h *MessageHandler) DownloadMedia(w http.ResponseWriter, r *http.Request) {
	var info domain.MediaDownloadInfo
	if err := json.NewDecoder(r.Body).Decode(&info); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid download info: "+err.Error())
		return
	}

	data, mimeType, err := h.waService.DownloadMedia(r.Context(), info)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// DownloadMediaByID streams a decrypted media attachment by message ID.
func (h *MessageHandler) DownloadMediaByID(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		id = r.URL.Query().Get("id")
	}
	if id == "" {
		WriteError(w, http.StatusBadRequest, "message id is required")
		return
	}

	data, mimeType, filename, err := h.waService.DownloadMediaByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrMessageNotFound) {
			WriteError(w, http.StatusNotFound, "message not found")
			return
		}
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if filename != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// GetChatMessages retrieves stored chat history for a given JID.
func (h *MessageHandler) GetChatMessages(w http.ResponseWriter, r *http.Request) {
	// Extract chatJID from path (using r.PathValue in Go 1.22+)
	chatJID := r.PathValue("jid")
	if chatJID == "" {
		chatJID = r.URL.Query().Get("jid")
	}

	limit := 100
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = parsed
		}
	}

	messages, err := h.waService.GetRecentMessages(r.Context(), chatJID, limit)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	WriteJSON(w, http.StatusOK, messages)
}

// GetAllRecentMessages retrieves recent messages across all conversations.
func (h *MessageHandler) GetAllRecentMessages(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
			limit = parsed
		}
	}

	messages, err := h.waService.GetAllRecentMessages(r.Context(), limit)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	WriteJSON(w, http.StatusOK, messages)
}

// GetAntiBanStats exposes live diagnostic metrics from the anti-ban guard.
func (h *MessageHandler) GetAntiBanStats(w http.ResponseWriter, r *http.Request) {
	stats := h.waService.GetAntiBanStats()
	WriteJSON(w, http.StatusOK, stats)
}

// PresenceRequest models incoming typing presence update requests.
type PresenceRequest struct {
	Recipient string `json:"recipient"`
	To        string `json:"to"`
	Receiver  string `json:"receiver"`
	Presence  string `json:"presence"`
	State     string `json:"state"`
}

// SendPresence handles typing indicators (composing / paused) for specific chats.
func (h *MessageHandler) SendPresence(w http.ResponseWriter, r *http.Request) {
	var req PresenceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	target := req.Recipient
	if target == "" {
		target = req.To
	}
	if target == "" {
		target = req.Receiver
	}
	if target == "" {
		WriteError(w, http.StatusBadRequest, "recipient is required")
		return
	}

	presenceState := req.Presence
	if presenceState == "" {
		presenceState = req.State
	}
	if presenceState == "" {
		presenceState = "composing"
	}

	if err := h.waService.SendChatPresence(r.Context(), target, presenceState); err != nil {
		log.Printf("[REST] SendPresence failed for %s (%s): %v", target, presenceState, err)
		if errors.Is(err, domain.ErrNotConnected) || errors.Is(err, domain.ErrNotLoggedIn) {
			WriteError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"recipient": target,
		"presence":  presenceState,
		"status":    "ok",
	})
}

// CheckNumbersRequest models requests for checking whether phone numbers are registered on WhatsApp.
type CheckNumbersRequest struct {
	Phones  []string `json:"phones"`
	Numbers []string `json:"numbers"`
	Phone   string   `json:"phone"`
}

// CheckNumbers queries WhatsApp via IsOnWhatsApp to detect active/inactive numbers.
func (h *MessageHandler) CheckNumbers(w http.ResponseWriter, r *http.Request) {
	var phones []string
	if r.Method == http.MethodGet {
		raw := r.URL.Query().Get("phones")
		if raw == "" {
			raw = r.URL.Query().Get("phone")
		}
		for _, p := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(p); t != "" {
				phones = append(phones, t)
			}
		}
	} else {
		var req CheckNumbersRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
			return
		}
		phones = append(phones, req.Phones...)
		phones = append(phones, req.Numbers...)
		if t := strings.TrimSpace(req.Phone); t != "" {
			phones = append(phones, t)
		}
	}

	if len(phones) == 0 {
		WriteError(w, http.StatusBadRequest, "at least one phone number is required")
		return
	}

	results, err := h.waService.CheckNumbers(r.Context(), phones)
	if err != nil {
		if errors.Is(err, domain.ErrNotConnected) || errors.Is(err, domain.ErrNotLoggedIn) {
			WriteError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	activeCount := 0
	for _, res := range results {
		if res.IsOnWhatsApp {
			activeCount++
		}
	}

	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"total":          len(results),
		"active_count":   activeCount,
		"inactive_count": len(results) - activeCount,
		"results":        results,
	})
}

// GetMessageStatus returns persisted send/delivered/read receipt status for a message ID.
func (h *MessageHandler) GetMessageStatus(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		WriteError(w, http.StatusBadRequest, "message id is required")
		return
	}

	status, err := h.waService.GetMessageStatus(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrMessageNotFound) {
			WriteError(w, http.StatusNotFound, "message not found")
			return
		}
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}

	WriteJSON(w, http.StatusOK, status)
}
