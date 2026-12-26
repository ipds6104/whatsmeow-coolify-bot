package ports

import (
	"context"
	"time"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
)

// WhatsAppClientPort defines the outbound driven port for the low-level WhatsApp engine (whatsmeow).
type WhatsAppClientPort interface {
	Connect() error
	Disconnect()
	IsConnected() bool
	IsLoggedIn() bool
	GetDeviceJID() string
	GetDeviceLID() string
	PairPhone(ctx context.Context, phone string, clientDisplayName string) (string, error)
	SendTextMessage(ctx context.Context, to string, text string, replyID string, mentions []string) (string, error)
	SendMediaMessage(ctx context.Context, to string, media domain.MediaMessage) (string, error)
	DownloadMedia(ctx context.Context, info domain.MediaDownloadInfo) ([]byte, error)
	SendChatPresence(ctx context.Context, to string, state string) error
	GetGroupInfo(ctx context.Context, groupJID string) (domain.GroupInfo, error)
	GetJoinedGroups(ctx context.Context) ([]domain.GroupInfo, error)
	GetProfilePicture(ctx context.Context, jid string, preview bool) (*domain.ProfilePictureResult, error)
	SetProfilePicture(ctx context.Context, jid string, avatar []byte) (string, error)
	SetStatusMessage(ctx context.Context, status string) error
	SendStatusBroadcast(ctx context.Context, status domain.StatusBroadcastMessage) (string, error)
	RevokeMessage(ctx context.Context, chatJID string, messageID string) error
	CheckNumbers(ctx context.Context, phones []string) ([]domain.NumberCheckResult, error)
	ResetDevice(ctx context.Context) error
	AddEventHandler(handler func(evt interface{}))
}

// SessionStorePort defines the outbound port for persistent storage of messages and sessions.
type SessionStorePort interface {
	SaveMessage(ctx context.Context, msg domain.ChatMessage) error
	UpdateMessageReceipt(ctx context.Context, messageID string, chatJID string, receiptType string, ts time.Time) error
	GetMessageByID(ctx context.Context, id string) (*domain.ChatMessage, error)
	GetMessages(ctx context.Context, chatJID string, limit int) ([]domain.ChatMessage, error)
	GetAllMessages(ctx context.Context, limit int) ([]domain.ChatMessage, error)
	HasSession(ctx context.Context) (bool, error)
	HasPriorInbound(ctx context.Context, chatJID string) (bool, error)
	CountOutboundColdChats(ctx context.Context, since time.Time) (int, error)
	CountOutboundSince(ctx context.Context, since time.Time) (int, error)
}

// NotifierPort defines the outbound port for sending real-time operational notifications (Discord, Webhooks).
type NotifierPort interface {
	Notify(ctx context.Context, message string) error
	NotifyPairingCode(ctx context.Context, code string, attempt int) error
	NotifyLogout(ctx context.Context, reason string) error
	NotifyAutoPairingExhausted(ctx context.Context, phone string) error
}

// AntiBanGuardPort defines the outbound port for message rate-limiting, human typing delays, and warmup tiers.
type AntiBanGuardPort interface {
	WaitSendPermit(ctx context.Context, targetJID string) error
	CheckColdChatPermit(hourlyUsed int, dailyUsed int) error
	RecordMessageSent(targetJID string)
	HydrateDailyCount(count int)
	SetColdCaps(hourlyCap int, dailyCap int)
	SetRestricted(until time.Time, reason string)
	GetWarmupStats() map[string]interface{}
	PruneStale(olderThan time.Duration) int
	ResetDaily()
}

// BackupStorePort defines the outbound port for persisting and retrieving chat backup archives.
type BackupStorePort interface {
	SaveBackup(ctx context.Context, result domain.BackupResult, data []byte) error
	ReadBackup(ctx context.Context, backupID string) (domain.BackupResult, []byte, error)
	ListBackups(ctx context.Context) ([]domain.BackupResult, error)
	PurgeOldBackups(ctx context.Context, retention time.Duration) (int, error)
}

// AudioMetadata contains extracted metadata for media rendering in WhatsApp.
type AudioMetadata struct {
	DurationSeconds uint32
	Waveform        []byte
}

// AudioProcessorPort defines the outbound driven port for inspecting, validating, and generating metadata for audio payloads.
type AudioProcessorPort interface {
	ProcessAudio(ctx context.Context, data []byte, mimeType string) (AudioMetadata, error)
}

