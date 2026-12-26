package rest

import (
	"net/http"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/ports"
)

type RouterConfig struct {
	APIKey              string
	SessionService      ports.SessionService
	WhatsAppService     ports.WhatsAppService
	BackupService       ports.BackupService
	DiagnosticsProvider func() map[string]interface{}
}

// NewRouter constructs the standard Go HTTP router with middleware chain and registered API routes.
func NewRouter(cfg RouterConfig) http.Handler {
	mux := http.NewServeMux()

	sessionH := NewSessionHandler(cfg.SessionService, cfg.APIKey)
	msgH := NewMessageHandler(cfg.WhatsAppService)
	groupH := NewGroupHandler(cfg.WhatsAppService)
	backupH := NewBackupHandler(cfg.BackupService)
	profileH := NewProfileHandler(cfg.WhatsAppService)

	// Healthcheck endpoint (Unauthenticated for Traefik / Coolify health monitoring)
	mux.HandleFunc("GET /healthz", sessionH.Healthz)

	// Interactive Web Pairing Dashboard
	mux.HandleFunc("GET /{$}", sessionH.WebPairingPage)
	mux.HandleFunc("GET /pair", sessionH.WebPairingPage)

	// Diagnostics & debug endpoint
	mux.HandleFunc("GET /api/v1/debug", func(w http.ResponseWriter, r *http.Request) {
		status, _ := cfg.SessionService.GetStatus(r.Context())
		recentMsgs, _ := cfg.WhatsAppService.GetAllRecentMessages(r.Context(), 50)
		diag := map[string]interface{}{
			"version":     "1.1.0",
			"session":     status,
			"recent_msgs": recentMsgs,
		}
		if cfg.DiagnosticsProvider != nil {
			for k, v := range cfg.DiagnosticsProvider() {
				diag[k] = v
			}
		}
		WriteJSON(w, http.StatusOK, diag)
	})

	// Session management endpoints
	mux.HandleFunc("GET /api/v1/session/status", sessionH.GetStatus)
	mux.HandleFunc("GET /api/v1/session/qr", sessionH.GetQRCode)
	mux.HandleFunc("POST /api/v1/session/pair", sessionH.RequestPairing)
	mux.HandleFunc("POST /api/v1/session/disconnect", sessionH.Disconnect)

	// Messaging endpoints
	mux.HandleFunc("POST /api/v1/messages/send-text", msgH.SendText)
	mux.HandleFunc("POST /api/v1/messages/send-media", msgH.SendMedia)
	mux.HandleFunc("POST /api/v1/media/download", msgH.DownloadMedia)
	mux.HandleFunc("GET /api/v1/media/{id}/download", msgH.DownloadMediaByID)
	mux.HandleFunc("GET /api/v1/media/{id}", msgH.DownloadMediaByID)
	mux.HandleFunc("POST /api/v1/chats/presence", msgH.SendPresence)
	mux.HandleFunc("POST /api/v1/presence", msgH.SendPresence)
	mux.HandleFunc("GET /api/v1/chats/{jid}/messages", msgH.GetChatMessages)
	mux.HandleFunc("GET /api/v1/messages/recent", msgH.GetAllRecentMessages)
	mux.HandleFunc("GET /api/v1/messages/{id}/status", msgH.GetMessageStatus)
	mux.HandleFunc("GET /api/v1/antiban/stats", msgH.GetAntiBanStats)

	// User number registration check endpoints (IsOnWhatsApp)
	mux.HandleFunc("POST /api/v1/user/check", msgH.CheckNumbers)
	mux.HandleFunc("GET /api/v1/user/check", msgH.CheckNumbers)

	// Group management endpoints
	mux.HandleFunc("GET /api/v1/groups", groupH.ListGroups)
	mux.HandleFunc("GET /api/v1/groups/{jid}", groupH.GetGroupInfo)

	// Backup and export endpoints
	mux.HandleFunc("POST /api/v1/groups/{jid}/backup", backupH.CreateBackup)
	mux.HandleFunc("POST /api/v1/backups", backupH.CreateBackup)
	mux.HandleFunc("GET /api/v1/backups", backupH.ListBackups)
	mux.HandleFunc("GET /api/v1/backups/{id}", backupH.DownloadBackup)

	// User Profile Picture & About endpoints
	mux.HandleFunc("GET /api/v1/user/profile-picture", profileH.GetProfilePicture)
	mux.HandleFunc("POST /api/v1/user/profile-picture", profileH.SetProfilePicture)
	mux.HandleFunc("DELETE /api/v1/user/profile-picture", profileH.RemoveProfilePicture)
	mux.HandleFunc("POST /api/v1/user/about", profileH.SetAboutStatus)

	// WhatsApp Status Broadcast (Stories) & Revocation endpoints
	mux.HandleFunc("GET /api/v1/status/list", profileH.ListStatusStories)
	mux.HandleFunc("GET /api/v1/status", profileH.ListStatusStories)
	mux.HandleFunc("POST /api/v1/status/send-story", profileH.SendStatusStory)
	mux.HandleFunc("POST /api/v1/status/send-text", profileH.SendStatusStory)
	mux.HandleFunc("POST /api/v1/status/send-media", profileH.SendStatusStory)
	mux.HandleFunc("POST /api/v1/status/revoke", profileH.RevokeStatusOrMessage)
	mux.HandleFunc("DELETE /api/v1/status/{id}", profileH.RevokeStatusOrMessage)
	mux.HandleFunc("POST /api/v1/messages/revoke", profileH.RevokeStatusOrMessage)

	// Wrap middleware chain: Recovery -> Logger -> CORS -> Auth
	handler := CORSMiddleware(mux)
	handler = AuthMiddleware(cfg.APIKey, handler)
	handler = LoggerMiddleware(handler)
	handler = RecoveryMiddleware(handler)

	return handler
}
