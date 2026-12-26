package ports

import (
	"context"
	"time"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
)

// SessionService defines the inbound driving port for WhatsApp session lifecycle operations.
type SessionService interface {
	Start(ctx context.Context) error
	GetStatus(ctx context.Context) (domain.SessionStatus, error)
	GetQRCode(ctx context.Context) (domain.QRCodeResult, error)
	SetQRCode(code string)
	RequestPairing(ctx context.Context, req domain.PairingRequest) (string, error)
	Disconnect(ctx context.Context) error
	SupervisorLoop(ctx context.Context)
}

// WhatsAppService defines the inbound driving port for interacting with WhatsApp messaging & data.
type WhatsAppService interface {
	SendText(ctx context.Context, msg domain.TextMessage) (string, error)
	SendMedia(ctx context.Context, msg domain.MediaMessage) (string, error)
	ListGroups(ctx context.Context) ([]domain.GroupInfo, error)
	GetGroupInfo(ctx context.Context, groupJID string) (domain.GroupInfo, error)
	DownloadMedia(ctx context.Context, info domain.MediaDownloadInfo) ([]byte, string, error)
	DownloadMediaByID(ctx context.Context, id string) ([]byte, string, string, error)
	SendChatPresence(ctx context.Context, to string, state string) error
	GetRecentMessages(ctx context.Context, chatJID string, limit int) ([]domain.ChatMessage, error)
	GetAllRecentMessages(ctx context.Context, limit int) ([]domain.ChatMessage, error)
	GetProfilePicture(ctx context.Context, jid string, preview bool) (*domain.ProfilePictureResult, error)
	SetProfilePicture(ctx context.Context, jid string, avatar []byte) (string, error)
	SetStatusMessage(ctx context.Context, status string) error
	SendStatusBroadcast(ctx context.Context, status domain.StatusBroadcastMessage) (string, error)
	RevokeMessage(ctx context.Context, chatJID string, messageID string) error
	CheckNumbers(ctx context.Context, phones []string) ([]domain.NumberCheckResult, error)
	GetMessageStatus(ctx context.Context, messageID string) (*domain.MessageStatusResult, error)
	GetAntiBanStats() map[string]interface{}
}

// BackupService defines the inbound driving port for creating and managing chat backups.
type BackupService interface {
	BackupGroupChat(ctx context.Context, req domain.BackupRequest) (domain.BackupResult, error)
	GetBackup(ctx context.Context, backupID string) (domain.BackupResult, []byte, error)
	ListBackups(ctx context.Context) ([]domain.BackupResult, error)
	PurgeOldBackups(ctx context.Context, retention time.Duration) (int, error)
}
