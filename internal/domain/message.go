package domain

import "time"

// MediaType represents supported WhatsApp media formats.
type MediaType string

const (
	MediaTypeImage    MediaType = "image"
	MediaTypeVideo    MediaType = "video"
	MediaTypeAudio    MediaType = "audio"
	MediaTypeVoice    MediaType = "voice"
	MediaTypeDocument MediaType = "document"
	MediaTypeSticker  MediaType = "sticker"
)

// TextMessage represents a payload for sending text to a contact or group.
type TextMessage struct {
	Recipient     string   `json:"recipient"`              // Phone number (e.g. 6281234567890) or Group JID (xxx@g.us)
	Content       string   `json:"content"`                // Message body
	ReplyToID     string   `json:"reply_to_id,omitempty"`  // Optional message ID being quoted
	MentionedJIDs []string `json:"mentioned_jids,omitempty"` // Optional WhatsApp JIDs/LIDs to tag/mention
	Mentions      []string `json:"mentions,omitempty"`       // Alias for mentioned_jids
	SkipTyping    bool     `json:"skip_typing,omitempty"`    // Optional: skip automatic composing presence if caller already sent it
}

// MediaMessage represents a payload for sending media files to WhatsApp.
type MediaMessage struct {
	Recipient string    `json:"recipient"`
	Type      MediaType `json:"type"`
	FileName  string    `json:"file_name"`
	MimeType  string    `json:"mime_type"`
	Caption   string    `json:"caption,omitempty"`
	Seconds   uint32    `json:"seconds,omitempty"`   // Audio/Voice/Video duration in seconds
	Waveform  []byte    `json:"waveform,omitempty"`  // Voice note 64-byte waveform visualization
	PTT       bool      `json:"ptt,omitempty"`       // Push-to-talk flag for voice notes
	Data      []byte    `json:"-"`                   // Binary payload (not rendered in JSON)
	DataB64   string    `json:"data_base64,omitempty"`
	ReplyToID string    `json:"reply_to_id,omitempty"`
}

// ChatMessage represents a received or archived WhatsApp message.
type ChatMessage struct {
	ID             string                 `json:"id"`
	ChatJID        string                 `json:"chat_jid"`
	SenderJID      string                 `json:"sender_jid"`
	SenderName     string                 `json:"sender_name,omitempty"`
	Timestamp      time.Time              `json:"timestamp"`
	IsFromMe       bool                   `json:"is_from_me"`
	Text           string                 `json:"text,omitempty"`
	MediaType      string                 `json:"media_type,omitempty"`
	HasMedia       bool                   `json:"has_media"`
	MediaInfo      *MediaDownloadInfo     `json:"media_info,omitempty"`
	RawData        map[string]interface{} `json:"raw_data,omitempty"`
	DeliveryStatus string                 `json:"delivery_status,omitempty"` // sent | delivered | read | played | retry
	DeliveredAt    *time.Time             `json:"delivered_at,omitempty"`
	ReadAt         *time.Time             `json:"read_at,omitempty"`
}

// NumberCheckResult represents whether a phone number is registered on WhatsApp.
type NumberCheckResult struct {
	Query          string `json:"query"`
	Normalized     string `json:"normalized"`
	IsOnWhatsApp   bool   `json:"is_on_whatsapp"`
	JID            string `json:"jid,omitempty"`
	PhoneNumberJID string `json:"phone_number_jid,omitempty"`
	IsBusiness     bool   `json:"is_business,omitempty"`
	VerifiedName   string `json:"verified_name,omitempty"`
}

// MessageStatusResult summarizes send, delivery, and read receipt status for a message.
type MessageStatusResult struct {
	MessageID      string     `json:"message_id"`
	ChatJID        string     `json:"chat_jid"`
	IsFromMe       bool       `json:"is_from_me"`
	Timestamp      time.Time  `json:"timestamp"`
	DeliveryStatus string     `json:"delivery_status"` // sent | delivered | read | played | retry
	DeliveredAt    *time.Time `json:"delivered_at,omitempty"`
	ReadAt         *time.Time `json:"read_at,omitempty"`
}

// MediaDownloadInfo holds decryption parameters needed by whatsmeow to download encrypted media.
type MediaDownloadInfo struct {
	DirectPath  string `json:"direct_path"`
	EncFileHash string `json:"enc_file_hash"`
	FileSha256  string `json:"file_sha256"`
	MediaKey    string `json:"media_key"`
	FileLength  uint64 `json:"file_length"`
	MimeType    string `json:"mime_type"`
	MediaType   string `json:"media_type"`
	Filename    string `json:"filename,omitempty"`
}
