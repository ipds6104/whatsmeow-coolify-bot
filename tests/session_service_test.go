package tests

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/service"
)

// MockClient implements ports.WhatsAppClientPort for unit tests
type MockClient struct {
	connected      bool
	loggedIn       bool
	pairCode       string
	pairErr        error
	pairCalls      int
	connectErr     error
	sendTextErr    error
	sentMsgs       []string
	presenceEvents []string
}

func (m *MockClient) Connect() error {
	if m.connectErr != nil {
		return m.connectErr
	}
	m.connected = true
	return nil
}

func (m *MockClient) Disconnect() {
	m.connected = false
}

func (m *MockClient) IsConnected() bool {
	return m.connected
}

func (m *MockClient) IsLoggedIn() bool {
	return m.loggedIn
}

func (m *MockClient) GetDeviceJID() string {
	return "6281234567890:1@s.whatsapp.net"
}

func (m *MockClient) GetDeviceLID() string {
	return "109389310636200:1@lid"
}

func (m *MockClient) PairPhone(ctx context.Context, phone string, clientDisplayName string) (string, error) {
	m.pairCalls++
	if m.pairErr != nil {
		return "", m.pairErr
	}
	m.pairCode = "1234-5678"
	return m.pairCode, nil
}

func (m *MockClient) SendTextMessage(ctx context.Context, to string, text string, replyID string, mentions []string) (string, error) {
	if m.sendTextErr != nil {
		return "", m.sendTextErr
	}
	m.sentMsgs = append(m.sentMsgs, text)
	return "MSG_12345", nil
}

func (m *MockClient) SendMediaMessage(ctx context.Context, to string, media domain.MediaMessage) (string, error) {
	return "MEDIA_12345", nil
}

func (m *MockClient) DownloadMedia(ctx context.Context, info domain.MediaDownloadInfo) ([]byte, error) {
	return []byte("fake_media_data"), nil
}

func (m *MockClient) SendChatPresence(ctx context.Context, to string, state string) error {
	m.presenceEvents = append(m.presenceEvents, state)
	return nil
}

func (m *MockClient) GetGroupInfo(ctx context.Context, groupJID string) (domain.GroupInfo, error) {
	return domain.GroupInfo{
		JID:  groupJID,
		Name: "Test Developer Group",
	}, nil
}

func (m *MockClient) GetJoinedGroups(ctx context.Context) ([]domain.GroupInfo, error) {
	return []domain.GroupInfo{
		{JID: "12345@g.us", Name: "Developer Team"},
	}, nil
}

func (m *MockClient) GetProfilePicture(ctx context.Context, jid string, preview bool) (*domain.ProfilePictureResult, error) {
	return &domain.ProfilePictureResult{
		JID: jid,
		URL: "https://example.com/mock-avatar.jpg",
	}, nil
}

func (m *MockClient) SetProfilePicture(ctx context.Context, jid string, avatar []byte) (string, error) {
	return "mock_pic_id_123", nil
}

func (m *MockClient) SetStatusMessage(ctx context.Context, status string) error {
	return nil
}

func (m *MockClient) SendStatusBroadcast(ctx context.Context, status domain.StatusBroadcastMessage) (string, error) {
	return "mock_status_broadcast_id", nil
}

func (m *MockClient) RevokeMessage(ctx context.Context, chatJID string, messageID string) error {
	return nil
}

func (m *MockClient) CheckNumbers(ctx context.Context, phones []string) ([]domain.NumberCheckResult, error) {
	results := make([]domain.NumberCheckResult, 0, len(phones))
	for _, p := range phones {
		isActive := p != "080000000000" && p != "628000000000"
		res := domain.NumberCheckResult{
			Query:        p,
			Normalized:   p,
			IsOnWhatsApp: isActive,
		}
		if isActive {
			res.JID = "6281234567890@s.whatsapp.net"
		}
		results = append(results, res)
	}
	return results, nil
}

func (m *MockClient) ResetDevice(ctx context.Context) error {
	return nil
}

func (m *MockClient) AddEventHandler(handler func(evt interface{})) {}

// MockNotifier implements ports.NotifierPort
type MockNotifier struct {
	notifs []string
	codes  []string
}

func (m *MockNotifier) Notify(ctx context.Context, message string) error {
	m.notifs = append(m.notifs, message)
	return nil
}

func (m *MockNotifier) NotifyPairingCode(ctx context.Context, code string, attempt int) error {
	m.codes = append(m.codes, code)
	return nil
}

func (m *MockNotifier) NotifyLogout(ctx context.Context, reason string) error {
	m.notifs = append(m.notifs, "logout: "+reason)
	return nil
}

func (m *MockNotifier) NotifyAutoPairingExhausted(ctx context.Context, phone string) error {
	m.notifs = append(m.notifs, "exhausted: "+phone)
	return nil
}

// MockStore implements ports.SessionStorePort
type MockStore struct {
	messages []domain.ChatMessage
}

func (m *MockStore) SaveMessage(ctx context.Context, msg domain.ChatMessage) error {
	if msg.DeliveryStatus == "" && msg.IsFromMe {
		msg.DeliveryStatus = "sent"
	}
	m.messages = append(m.messages, msg)
	return nil
}

func (m *MockStore) UpdateMessageReceipt(ctx context.Context, messageID string, chatJID string, receiptType string, ts time.Time) error {
	for i := range m.messages {
		if m.messages[i].ID != messageID {
			continue
		}
		switch receiptType {
		case "", "delivered":
			if m.messages[i].DeliveredAt == nil {
				t := ts
				m.messages[i].DeliveredAt = &t
			}
			if m.messages[i].DeliveryStatus != "read" && m.messages[i].DeliveryStatus != "played" {
				m.messages[i].DeliveryStatus = "delivered"
			}
		case "read", "read-self":
			if m.messages[i].DeliveredAt == nil {
				t := ts
				m.messages[i].DeliveredAt = &t
			}
			if m.messages[i].ReadAt == nil {
				t := ts
				m.messages[i].ReadAt = &t
			}
			if m.messages[i].DeliveryStatus != "played" {
				m.messages[i].DeliveryStatus = "read"
			}
		case "played":
			if m.messages[i].DeliveredAt == nil {
				t := ts
				m.messages[i].DeliveredAt = &t
			}
			if m.messages[i].ReadAt == nil {
				t := ts
				m.messages[i].ReadAt = &t
			}
			m.messages[i].DeliveryStatus = "played"
		case "retry":
			if m.messages[i].DeliveryStatus == "" || m.messages[i].DeliveryStatus == "sent" {
				m.messages[i].DeliveryStatus = "retry"
			}
		}
	}
	return nil
}

func (m *MockStore) GetMessageByID(ctx context.Context, id string) (*domain.ChatMessage, error) {
	for _, msg := range m.messages {
		if msg.ID == id {
			return &msg, nil
		}
	}
	return nil, nil
}

func (m *MockStore) GetMessages(ctx context.Context, chatJID string, limit int) ([]domain.ChatMessage, error) {
	return m.messages, nil
}

func (m *MockStore) GetAllMessages(ctx context.Context, limit int) ([]domain.ChatMessage, error) {
	return m.messages, nil
}

func (m *MockStore) HasSession(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *MockStore) HasPriorInbound(ctx context.Context, chatJID string) (bool, error) {
	for _, msg := range m.messages {
		if msg.ChatJID == chatJID && !msg.IsFromMe {
			return true, nil
		}
	}
	return false, nil
}

func (m *MockStore) CountOutboundColdChats(ctx context.Context, since time.Time) (int, error) {
	seen := make(map[string]struct{})
	for _, msg := range m.messages {
		if !msg.IsFromMe || msg.Timestamp.Before(since) {
			continue
		}
		if strings.HasSuffix(msg.ChatJID, "@g.us") || strings.HasSuffix(msg.ChatJID, "@broadcast") {
			continue
		}
		hadPrior := false
		for _, prev := range m.messages {
			if prev.ChatJID == msg.ChatJID && !prev.IsFromMe && prev.Timestamp.Before(msg.Timestamp) {
				hadPrior = true
				break
			}
		}
		if !hadPrior {
			seen[msg.ChatJID] = struct{}{}
		}
	}
	return len(seen), nil
}

func (m *MockStore) CountOutboundSince(ctx context.Context, since time.Time) (int, error) {
	count := 0
	for _, msg := range m.messages {
		if msg.IsFromMe && !msg.Timestamp.Before(since) {
			count++
		}
	}
	return count, nil
}

func TestSessionService_ConnectWhenLoggedIn(t *testing.T) {
	mockCli := &MockClient{loggedIn: true}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}

	svc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")

	ctx := context.Background()
	err := svc.Start(ctx)
	if err != nil {
		t.Fatalf("expected start to succeed: %v", err)
	}

	if !mockCli.IsConnected() {
		t.Errorf("expected client to be connected")
	}

	status, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatalf("get status error: %v", err)
	}

	if !status.IsConnected || !status.IsLoggedIn {
		t.Errorf("expected connected and logged in, got %+v", status)
	}
}

func TestSessionService_RequestPairing(t *testing.T) {
	mockCli := &MockClient{loggedIn: false}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}

	svc := service.NewSessionService(mockCli, mockNotif, mockStore, "", "TestBot")

	ctx := context.Background()
	code, err := svc.RequestPairing(ctx, domain.PairingRequest{
		PhoneNumber: "6281234567890",
	})
	if err != nil {
		t.Fatalf("request pairing failed: %v", err)
	}

	if code != "1234-5678" {
		t.Errorf("expected code 1234-5678, got %s", code)
	}

	if len(mockNotif.codes) == 0 || mockNotif.codes[0] != "1234-5678" {
		t.Errorf("expected pairing code sent to notifier")
	}
}

func TestSessionService_Disconnect(t *testing.T) {
	mockCli := &MockClient{connected: true, loggedIn: true}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}

	svc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")

	ctx := context.Background()
	err := svc.Disconnect(ctx)
	if err != nil {
		t.Fatalf("disconnect failed: %v", err)
	}

	if mockCli.IsConnected() {
		t.Errorf("expected client to be disconnected")
	}
}

func TestSessionService_QRCode(t *testing.T) {
	mockCli := &MockClient{loggedIn: false}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}

	svc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	svc.SetQRCode("2@mock_qr_code_string,1234,5678")

	qr, err := svc.GetQRCode(context.Background())
	if err != nil {
		t.Fatalf("get qr error: %v", err)
	}
	if qr.IsLoggedIn {
		t.Errorf("expected not logged in")
	}
	if qr.QRCode != "2@mock_qr_code_string,1234,5678" {
		t.Errorf("unexpected qr code: %s", qr.QRCode)
	}
}

func TestSessionService_StartWithoutSessionConnectsWithoutPairingSpam(t *testing.T) {
	mockCli := &MockClient{loggedIn: false, connected: false}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}

	svc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("expected start to succeed: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	if !mockCli.IsConnected() {
		t.Errorf("expected client to connect for QR readiness")
	}
	if mockCli.pairCalls != 0 {
		t.Errorf("expected 0 automatic PairPhone calls on startup, got %d", mockCli.pairCalls)
	}
}

func TestSessionService_AutoPairingStopsImmediatelyOn429(t *testing.T) {
	mockCli := &MockClient{
		loggedIn:  false,
		connected: true,
		pairErr:   errors.New("info query returned status 429: rate-overlimit"),
	}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}

	svc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go svc.SupervisorLoop(ctx)
	svc.TriggerLoggedOut("401: logged out from another device")

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if len(mockNotif.notifs) >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if mockCli.pairCalls != 1 {
		t.Errorf("expected auto-pairing to stop after 1st 429 error, got %d calls", mockCli.pairCalls)
	}
	joined := strings.Join(mockNotif.notifs, "\n")
	if !strings.Contains(joined, "429") || !strings.Contains(joined, "exhausted:") {
		t.Errorf("expected 429 stop and exhausted notifications, got: %s", joined)
	}
}
