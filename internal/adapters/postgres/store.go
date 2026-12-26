package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/ports"
)

// Store provides persistence for chat messages and tracks whatsmeow session existence.
type Store struct {
	db *sql.DB
}

var _ ports.SessionStorePort = (*Store)(nil)

func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// Migrate creates necessary tables and indexes for message persistence and backup queries.
func (s *Store) Migrate(ctx context.Context) error {
	queries := []string{
		`CREATE TABLE IF NOT EXISTS chat_messages (
			id VARCHAR(128) PRIMARY KEY,
			chat_jid VARCHAR(128) NOT NULL,
			sender_jid VARCHAR(128) NOT NULL,
			sender_name TEXT,
			timestamp TIMESTAMPTZ NOT NULL,
			is_from_me BOOLEAN NOT NULL,
			text TEXT,
			media_type VARCHAR(64),
			has_media BOOLEAN NOT NULL DEFAULT FALSE,
			media_info JSONB,
			raw_data JSONB,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_messages_chat_ts ON chat_messages(chat_jid, timestamp DESC)`,
		`ALTER TABLE chat_messages ADD COLUMN IF NOT EXISTS delivery_status VARCHAR(32) NOT NULL DEFAULT ''`,
		`ALTER TABLE chat_messages ADD COLUMN IF NOT EXISTS delivered_at TIMESTAMPTZ`,
		`ALTER TABLE chat_messages ADD COLUMN IF NOT EXISTS read_at TIMESTAMPTZ`,
	}
	for i, q := range queries {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("postgres migration query %d failed: %w", i+1, err)
		}
	}
	log.Println("[MIGRATE] Database chat_messages schema ready")
	return nil
}

// SaveMessage stores an incoming or outgoing message into the Postgres store.
func (s *Store) SaveMessage(ctx context.Context, msg domain.ChatMessage) error {
	mediaJSON, err := json.Marshal(msg.MediaInfo)
	if err != nil {
		mediaJSON = []byte("{}")
	}

	rawJSON, err := json.Marshal(msg.RawData)
	if err != nil {
		rawJSON = []byte("{}")
	}

	deliveryStatus := msg.DeliveryStatus
	if deliveryStatus == "" && msg.IsFromMe {
		deliveryStatus = "sent"
	}

	query := `
	INSERT INTO chat_messages (id, chat_jid, sender_jid, sender_name, timestamp, is_from_me, text, media_type, has_media, media_info, raw_data, delivery_status, delivered_at, read_at)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	ON CONFLICT (id) DO UPDATE SET
		text = EXCLUDED.text,
		media_type = EXCLUDED.media_type,
		has_media = EXCLUDED.has_media,
		media_info = EXCLUDED.media_info,
		delivery_status = CASE
			WHEN chat_messages.delivery_status IN ('read', 'played') THEN chat_messages.delivery_status
			WHEN chat_messages.delivery_status = 'delivered' AND EXCLUDED.delivery_status IN ('', 'sent', 'retry') THEN chat_messages.delivery_status
			WHEN EXCLUDED.delivery_status <> '' THEN EXCLUDED.delivery_status
			ELSE chat_messages.delivery_status
		END;
	`
	_, err = s.db.ExecContext(ctx, query,
		msg.ID,
		msg.ChatJID,
		msg.SenderJID,
		msg.SenderName,
		msg.Timestamp,
		msg.IsFromMe,
		msg.Text,
		msg.MediaType,
		msg.HasMedia,
		mediaJSON,
		rawJSON,
		deliveryStatus,
		msg.DeliveredAt,
		msg.ReadAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save message %s: %w", msg.ID, err)
	}
	return nil
}

// UpdateMessageReceipt monotonically promotes delivery/read status for an outgoing message.
func (s *Store) UpdateMessageReceipt(ctx context.Context, messageID string, chatJID string, receiptType string, ts time.Time) error {
	if messageID == "" {
		return nil
	}
	if ts.IsZero() {
		ts = time.Now()
	}

	var status string
	switch receiptType {
	case "", "delivered":
		status = "delivered"
	case "read", "read-self":
		status = "read"
	case "played":
		status = "played"
	case "retry":
		status = "retry"
	default:
		// Ignore internal/self-device receipts ("sender", "inactive", "peer_msg", "hist_sync")
		return nil
	}

	var query string
	switch status {
	case "delivered":
		query = `
		UPDATE chat_messages
		SET delivered_at = COALESCE(delivered_at, $2),
		    delivery_status = CASE
		        WHEN delivery_status IN ('read', 'played') THEN delivery_status
		        ELSE 'delivered'
		    END
		WHERE id = $1;`
	case "read":
		query = `
		UPDATE chat_messages
		SET delivered_at = COALESCE(delivered_at, $2),
		    read_at = COALESCE(read_at, $2),
		    delivery_status = CASE
		        WHEN delivery_status = 'played' THEN delivery_status
		        ELSE 'read'
		    END
		WHERE id = $1;`
	case "played":
		query = `
		UPDATE chat_messages
		SET delivered_at = COALESCE(delivered_at, $2),
		    read_at = COALESCE(read_at, $2),
		    delivery_status = 'played'
		WHERE id = $1;`
	case "retry":
		query = `
		UPDATE chat_messages
		SET delivery_status = CASE
		        WHEN delivery_status IN ('', 'sent') THEN 'retry'
		        ELSE delivery_status
		    END
		WHERE id = $1;`
	}

	if status == "retry" {
		_, err := s.db.ExecContext(ctx, query, messageID)
		return err
	}
	_, err := s.db.ExecContext(ctx, query, messageID, ts)
	return err
}

// GetMessages queries recent messages from a specific chat or group in descending order.
func (s *Store) GetMessages(ctx context.Context, chatJID string, limit int) ([]domain.ChatMessage, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}

	query := `
	SELECT id, chat_jid, sender_jid, COALESCE(sender_name, ''), timestamp, is_from_me, COALESCE(text, ''), COALESCE(media_type, ''), has_media, media_info, raw_data, COALESCE(delivery_status, ''), delivered_at, read_at
	FROM chat_messages
	WHERE chat_jid = $1
	ORDER BY timestamp DESC
	LIMIT $2;
	`

	rows, err := s.db.QueryContext(ctx, query, chatJID, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query messages for %s: %w", chatJID, err)
	}
	defer rows.Close()

	var messages []domain.ChatMessage
	for rows.Next() {
		var msg domain.ChatMessage
		var mediaJSON, rawJSON []byte
		var deliveredAt, readAt sql.NullTime

		err := rows.Scan(
			&msg.ID,
			&msg.ChatJID,
			&msg.SenderJID,
			&msg.SenderName,
			&msg.Timestamp,
			&msg.IsFromMe,
			&msg.Text,
			&msg.MediaType,
			&msg.HasMedia,
			&mediaJSON,
			&rawJSON,
			&msg.DeliveryStatus,
			&deliveredAt,
			&readAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scan message error: %w", err)
		}
		if deliveredAt.Valid {
			t := deliveredAt.Time
			msg.DeliveredAt = &t
		}
		if readAt.Valid {
			t := readAt.Time
			msg.ReadAt = &t
		}

		if len(mediaJSON) > 0 && string(mediaJSON) != "null" {
			var info domain.MediaDownloadInfo
			if err := json.Unmarshal(mediaJSON, &info); err == nil {
				msg.MediaInfo = &info
			}
		}

		if len(rawJSON) > 0 && string(rawJSON) != "null" {
			var raw map[string]interface{}
			if err := json.Unmarshal(rawJSON, &raw); err == nil {
				msg.RawData = raw
			}
		}

		messages = append(messages, msg)
	}

	return messages, nil
}

// GetAllMessages queries recent messages across all chats in descending order.
func (s *Store) GetAllMessages(ctx context.Context, limit int) ([]domain.ChatMessage, error) {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}

	query := `
	SELECT id, chat_jid, sender_jid, COALESCE(sender_name, ''), timestamp, is_from_me, COALESCE(text, ''), COALESCE(media_type, ''), has_media, media_info, raw_data, COALESCE(delivery_status, ''), delivered_at, read_at
	FROM chat_messages
	ORDER BY timestamp DESC
	LIMIT $1;
	`

	rows, err := s.db.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query all messages: %w", err)
	}
	defer rows.Close()

	var messages []domain.ChatMessage
	for rows.Next() {
		var msg domain.ChatMessage
		var mediaJSON, rawJSON []byte
		var deliveredAt, readAt sql.NullTime

		err := rows.Scan(
			&msg.ID,
			&msg.ChatJID,
			&msg.SenderJID,
			&msg.SenderName,
			&msg.Timestamp,
			&msg.IsFromMe,
			&msg.Text,
			&msg.MediaType,
			&msg.HasMedia,
			&mediaJSON,
			&rawJSON,
			&msg.DeliveryStatus,
			&deliveredAt,
			&readAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scan message error: %w", err)
		}
		if deliveredAt.Valid {
			t := deliveredAt.Time
			msg.DeliveredAt = &t
		}
		if readAt.Valid {
			t := readAt.Time
			msg.ReadAt = &t
		}

		if len(mediaJSON) > 0 && string(mediaJSON) != "null" {
			var info domain.MediaDownloadInfo
			if err := json.Unmarshal(mediaJSON, &info); err == nil {
				msg.MediaInfo = &info
			}
		}

		if len(rawJSON) > 0 && string(rawJSON) != "null" {
			var raw map[string]interface{}
			if err := json.Unmarshal(rawJSON, &raw); err == nil {
				msg.RawData = raw
			}
		}

		messages = append(messages, msg)
	}

	return messages, nil
}

// GetMessageByID retrieves a single message by its unique ID.
func (s *Store) GetMessageByID(ctx context.Context, id string) (*domain.ChatMessage, error) {
	query := `
	SELECT id, chat_jid, sender_jid, COALESCE(sender_name, ''), timestamp, is_from_me, COALESCE(text, ''), COALESCE(media_type, ''), has_media, media_info, raw_data, COALESCE(delivery_status, ''), delivered_at, read_at
	FROM chat_messages
	WHERE id = $1;
	`
	row := s.db.QueryRowContext(ctx, query, id)

	var msg domain.ChatMessage
	var mediaJSON, rawJSON []byte
	var deliveredAt, readAt sql.NullTime

	err := row.Scan(
		&msg.ID,
		&msg.ChatJID,
		&msg.SenderJID,
		&msg.SenderName,
		&msg.Timestamp,
		&msg.IsFromMe,
		&msg.Text,
		&msg.MediaType,
		&msg.HasMedia,
		&mediaJSON,
		&rawJSON,
		&msg.DeliveryStatus,
		&deliveredAt,
		&readAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to query message %s: %w", id, err)
	}
	if deliveredAt.Valid {
		t := deliveredAt.Time
		msg.DeliveredAt = &t
	}
	if readAt.Valid {
		t := readAt.Time
		msg.ReadAt = &t
	}

	if len(mediaJSON) > 0 && string(mediaJSON) != "null" {
		var info domain.MediaDownloadInfo
		if err := json.Unmarshal(mediaJSON, &info); err == nil {
			msg.MediaInfo = &info
		}
	}

	if len(rawJSON) > 0 && string(rawJSON) != "null" {
		var raw map[string]interface{}
		if err := json.Unmarshal(rawJSON, &raw); err == nil {
			msg.RawData = raw
		}
	}

	return &msg, nil
}

// HasSession checks if whatsmeow has an active registered device session in the database.
func (s *Store) HasSession(ctx context.Context) (bool, error) {
	var count int
	// whatsmeow creates "whatsmeow_device" table
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_name = 'whatsmeow_device'").Scan(&count)
	if err != nil {
		return false, err
	}
	if count == 0 {
		return false, nil
	}

	var deviceCount int
	err = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM whatsmeow_device").Scan(&deviceCount)
	if err != nil {
		return false, err
	}

	return deviceCount > 0, nil
}

// HasPriorInbound returns true if the given chat already has at least one inbound message from the remote party.
func (s *Store) HasPriorInbound(ctx context.Context, chatJID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM chat_messages WHERE chat_jid = $1 AND is_from_me = false LIMIT 1);`,
		chatJID,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("failed to check prior inbound for %s: %w", chatJID, err)
	}
	return exists, nil
}

// CountOutboundColdChats counts distinct direct-message recipients contacted since the given time
// who had no prior inbound message before that outbound message.
func (s *Store) CountOutboundColdChats(ctx context.Context, since time.Time) (int, error) {
	query := `
	SELECT COUNT(DISTINCT m.chat_jid)
	FROM chat_messages m
	WHERE m.is_from_me = true
	  AND m.timestamp >= $1
	  AND m.chat_jid NOT LIKE '%@g.us'
	  AND m.chat_jid <> 'status@broadcast'
	  AND m.chat_jid NOT LIKE '%@broadcast'
	  AND NOT EXISTS (
		SELECT 1 FROM chat_messages prev
		WHERE prev.chat_jid = m.chat_jid
		  AND prev.is_from_me = false
		  AND prev.timestamp < m.timestamp
	  );
	`
	var count int
	if err := s.db.QueryRowContext(ctx, query, since).Scan(&count); err != nil {
		return 0, fmt.Errorf("failed to count outbound cold chats: %w", err)
	}
	return count, nil
}

// CountOutboundSince returns the total number of outbound messages persisted since the given time.
func (s *Store) CountOutboundSince(ctx context.Context, since time.Time) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM chat_messages WHERE is_from_me = true AND timestamp >= $1;`,
		since,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count outbound messages: %w", err)
	}
	return count, nil
}
