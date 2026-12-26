package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/adapters/antiban"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/adapters/audio"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/adapters/backup"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/adapters/rest"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/service"
)

func setupTestRouter(t *testing.T, apiKey string) http.Handler {
	tempDir, err := os.MkdirTemp("", "wa_rest_test_*")
	if err != nil {
		t.Fatalf("temp dir error: %v", err)
	}

	mockCli := &MockClient{connected: true, loggedIn: true}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{
		messages: []domain.ChatMessage{
			{ID: "1", ChatJID: "group1@g.us", Text: "Hello group"},
		},
	}
	guard := antiban.NewGuard("relaxed")
	fileStore, err := backup.NewFileStore(tempDir)
	if err != nil {
		t.Fatalf("file store error: %v", err)
	}

	sessionSvc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	waSvc := service.NewWhatsAppService(mockCli, guard, mockStore, audio.NewProcessor())
	backupSvc := service.NewBackupService(mockCli, mockStore, fileStore)

	return rest.NewRouter(rest.RouterConfig{
		APIKey:          apiKey,
		SessionService:  sessionSvc,
		WhatsAppService: waSvc,
		BackupService:   backupSvc,
	})
}

func TestREST_Healthz(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}
	if w.Body.String() != "ok" {
		t.Errorf("expected body 'ok', got '%s'", w.Body.String())
	}
}

func TestREST_AuthEnforcement(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	// 1. Without API Key -> 401 Unauthorized
	reqUnauthorized := httptest.NewRequest(http.MethodGet, "/api/v1/session/status", nil)
	wUnauth := httptest.NewRecorder()
	router.ServeHTTP(wUnauth, reqUnauthorized)

	if wUnauth.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", wUnauth.Code)
	}

	// 2. With X-API-Key Header -> 200 OK
	reqAuthorized := httptest.NewRequest(http.MethodGet, "/api/v1/session/status", nil)
	reqAuthorized.Header.Set("X-API-Key", "secret-key-123")
	wAuth := httptest.NewRecorder()
	router.ServeHTTP(wAuth, reqAuthorized)

	if wAuth.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", wAuth.Code)
	}
}

func TestREST_SendTextMessage(t *testing.T) {
	router := setupTestRouter(t, "")

	payload := domain.TextMessage{
		Recipient: "6281234567890@s.whatsapp.net",
		Content:   "Pesan uji coba via REST API",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages/send-text", bytes.NewReader(body))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d (body: %s)", w.Code, w.Body.String())
	}

	var resp rest.APIResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if !resp.Success {
		t.Errorf("expected success true, got false")
	}
}

func TestREST_SendTextMessage_WithMentions(t *testing.T) {
	router := setupTestRouter(t, "")

	payload := domain.TextMessage{
		Recipient:     "1203630123456789@g.us",
		Content:       "Halo @6289625345646 dan @87097809592405!",
		ReplyToID:     "ORIGINAL_123",
		MentionedJIDs: []string{"6289625345646@s.whatsapp.net", "87097809592405@lid"},
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages/send-text", bytes.NewReader(body))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d (body: %s)", w.Code, w.Body.String())
	}

	var resp rest.APIResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if !resp.Success {
		t.Errorf("expected success true, got false")
	}
}

func TestREST_ListGroups(t *testing.T) {
	router := setupTestRouter(t, "")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/groups", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}
}

func TestREST_CreateGroupBackup(t *testing.T) {
	router := setupTestRouter(t, "")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/groups/12345@g.us/backup", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d (body: %s)", w.Code, w.Body.String())
	}
}

func TestREST_GetQRCode(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	// Test JSON format
	req := httptest.NewRequest(http.MethodGet, "/api/v1/session/qr?format=json", nil)
	req.Header.Set("X-API-Key", "secret-key-123")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	// Test HTML format
	reqHTML := httptest.NewRequest(http.MethodGet, "/api/v1/session/qr", nil)
	reqHTML.Header.Set("X-API-Key", "secret-key-123")
	reqHTML.Header.Set("Accept", "text/html")
	wHTML := httptest.NewRecorder()
	router.ServeHTTP(wHTML, reqHTML)

	if wHTML.Code != http.StatusOK {
		t.Errorf("expected status 200 for HTML view, got %d", wHTML.Code)
	}
}

func TestREST_GetAntiBanStats(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/antiban/stats", nil)
	req.Header.Set("X-API-Key", "secret-key-123")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to parse json response: %v", err)
	}

	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected data field in response")
	}

	if data["preset"] != "relaxed" {
		t.Errorf("expected preset relaxed, got %v", data["preset"])
	}
}

func TestREST_SendPresence(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	payload := map[string]interface{}{
		"recipient": "6289625345646@s.whatsapp.net",
		"presence":  "composing",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/chats/presence", bytes.NewReader(body))
	req.Header.Set("X-API-Key", "secret-key-123")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d (body: %s)", w.Code, w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to parse json response: %v", err)
	}

	data, ok := resp["data"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected data field in response")
	}

	if data["presence"] != "composing" {
		t.Errorf("expected presence composing, got %v", data["presence"])
	}

	// Also test fallback endpoint /api/v1/presence with 'state' and 'to'
	payload2 := map[string]interface{}{
		"to":    "1203630123456789@g.us",
		"state": "paused",
	}
	body2, _ := json.Marshal(payload2)

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/presence", bytes.NewReader(body2))
	req2.Header.Set("X-API-Key", "secret-key-123")
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("expected status 200 on fallback endpoint, got %d (body: %s)", w2.Code, w2.Body.String())
	}
}

func TestREST_WebPairingDashboard(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	// 1. Test root / route without API key
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)

	if w1.Code != http.StatusOK {
		t.Fatalf("expected status 200 on root /, got %d", w1.Code)
	}
	if !strings.Contains(w1.Body.String(), "Device Pairing Dashboard") {
		t.Errorf("expected HTML body to contain 'Device Pairing Dashboard'")
	}

	// 2. Test /pair route without API key
	req2 := httptest.NewRequest(http.MethodGet, "/pair", nil)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("expected status 200 on /pair, got %d", w2.Code)
	}
	if !strings.Contains(w2.Body.String(), "Device Pairing Dashboard") {
		t.Errorf("expected HTML body to contain 'Device Pairing Dashboard'")
	}
}

func TestREST_AuthMiddlewareQueryKey(t *testing.T) {
	router := setupTestRouter(t, "secret-key-123")

	// Test authenticated endpoint with ?key= query param
	req := httptest.NewRequest(http.MethodGet, "/api/v1/session/status?key=secret-key-123", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200 when using ?key= query param, got %d", w.Code)
	}
}

func TestREST_SendPresence_Returns503WhenDisconnected(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "wa_rest_disc_test_*")
	if err != nil {
		t.Fatalf("temp dir error: %v", err)
	}
	defer os.RemoveAll(tempDir)

	mockCli := &MockClient{connected: false, loggedIn: true}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}
	guard := antiban.NewGuard("relaxed")
	fileStore, err := backup.NewFileStore(tempDir)
	if err != nil {
		t.Fatalf("file store error: %v", err)
	}

	sessionSvc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	waSvc := service.NewWhatsAppService(mockCli, guard, mockStore, audio.NewProcessor())
	backupSvc := service.NewBackupService(mockCli, mockStore, fileStore)

	router := rest.NewRouter(rest.RouterConfig{
		APIKey:          "secret-key-123",
		SessionService:  sessionSvc,
		WhatsAppService: waSvc,
		BackupService:   backupSvc,
	})

	payload := map[string]interface{}{
		"recipient": "6289625345646@s.whatsapp.net",
		"presence":  "composing",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/chats/presence", bytes.NewReader(body))
	req.Header.Set("X-API-Key", "secret-key-123")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected status 503 when disconnected, got %d (body: %s)", w.Code, w.Body.String())
	}
}

func TestREST_CheckNumbersAndMessageStatus(t *testing.T) {
	const apiKey = "secret-key-123"
	mockCli := &MockClient{connected: true, loggedIn: true}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}
	guard := antiban.NewGuard("relaxed")
	tempDir := t.TempDir()
	fileStore, err := backup.NewFileStore(tempDir)
	if err != nil {
		t.Fatalf("file store error: %v", err)
	}
	sessionSvc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	waSvc := service.NewWhatsAppService(mockCli, guard, mockStore, audio.NewProcessor())
	backupSvc := service.NewBackupService(mockCli, mockStore, fileStore)
	router := rest.NewRouter(rest.RouterConfig{
		APIKey:          apiKey,
		SessionService:  sessionSvc,
		WhatsAppService: waSvc,
		BackupService:   backupSvc,
	})

	// 1. POST /api/v1/user/check returns active and inactive counts
	body := `{"phones":["081234567890","080000000000"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/user/check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", apiKey)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for POST /api/v1/user/check, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"active_count":1`) || !strings.Contains(w.Body.String(), `"inactive_count":1`) {
		t.Fatalf("unexpected check-numbers payload: %s", w.Body.String())
	}

	// 2. Save outgoing message, promote receipt delivered -> read, ensure no downgrade on late delivered
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	_ = mockStore.SaveMessage(ctx, domain.ChatMessage{
		ID:        "MSG_RCPT_1",
		ChatJID:   "6281234567890@s.whatsapp.net",
		SenderJID: "628982157341@s.whatsapp.net",
		Timestamp: now,
		IsFromMe:  true,
		Text:      "Halo tes",
	})
	_ = mockStore.UpdateMessageReceipt(ctx, "MSG_RCPT_1", "6281234567890@s.whatsapp.net", "delivered", now.Add(2*time.Second))
	_ = mockStore.UpdateMessageReceipt(ctx, "MSG_RCPT_1", "6281234567890@s.whatsapp.net", "read", now.Add(5*time.Second))
	_ = mockStore.UpdateMessageReceipt(ctx, "MSG_RCPT_1", "6281234567890@s.whatsapp.net", "delivered", now.Add(6*time.Second))

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/messages/MSG_RCPT_1/status", nil)
	req2.Header.Set("X-API-Key", apiKey)
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 for message status, got %d (%s)", w2.Code, w2.Body.String())
	}
	if !strings.Contains(w2.Body.String(), `"delivery_status":"read"`) || !strings.Contains(w2.Body.String(), `"delivered_at"`) || !strings.Contains(w2.Body.String(), `"read_at"`) {
		t.Fatalf("unexpected message status payload: %s", w2.Body.String())
	}

	// 3. Unknown message ID returns 404
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/messages/DOES_NOT_EXIST/status", nil)
	req3.Header.Set("X-API-Key", apiKey)
	w3 := httptest.NewRecorder()
	router.ServeHTTP(w3, req3)
	if w3.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown message ID, got %d", w3.Code)
	}
}

func TestREST_ColdChatLimitReturns429(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "wa_rest_429_*")
	if err != nil {
		t.Fatalf("temp dir error: %v", err)
	}
	defer os.RemoveAll(tempDir)

	mockCli := &MockClient{connected: true, loggedIn: true}
	mockNotif := &MockNotifier{}
	mockStore := &MockStore{}
	now := time.Now()
	for i := 0; i < 12; i++ {
		mockStore.messages = append(mockStore.messages, domain.ChatMessage{
			ID:        "OUT_" + strings.Repeat("A", i+1),
			ChatJID:   "628111000" + string(rune('a'+i)) + "@s.whatsapp.net",
			Timestamp: now.Add(-5 * time.Minute),
			IsFromMe:  true,
		})
	}
	guard := antiban.NewGuard("relaxed") // ColdHourlyCap = 12
	fileStore, err := backup.NewFileStore(tempDir)
	if err != nil {
		t.Fatalf("file store error: %v", err)
	}
	sessionSvc := service.NewSessionService(mockCli, mockNotif, mockStore, "6281234567890", "TestBot")
	waSvc := service.NewWhatsAppService(mockCli, guard, mockStore, audio.NewProcessor())
	backupSvc := service.NewBackupService(mockCli, mockStore, fileStore)
	router := rest.NewRouter(rest.RouterConfig{
		SessionService:  sessionSvc,
		WhatsAppService: waSvc,
		BackupService:   backupSvc,
	})

	body, _ := json.Marshal(domain.TextMessage{
		Recipient: "628999000999@s.whatsapp.net",
		Content:   "cold message #13",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/messages/send-text", bytes.NewReader(body))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected HTTP 429 for cold-chat hourly limit, got %d (body: %s)", w.Code, w.Body.String())
	}
}


