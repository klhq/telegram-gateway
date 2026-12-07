package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestMatchCommand(t *testing.T) {
	tests := []struct {
		text   string
		want   string
		wantOK bool
	}{
		{"/status", "status", true},
		{"/status now", "status", true},
		{"/status\nmore", "status", true},
		{"/status@test_bot", "status", true},
		{"/status@Test_Bot arg", "status", true},
		{"/Status", "status", true},
		{"/status@other_bot", "", false},
		{"/", "", false},
		{"/@test_bot", "", false},
		{"status", "", false},
		{"hello /status", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, ok := matchCommand(tt.text, "test_bot")
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("matchCommand(%q) = (%q, %v), want (%q, %v)", tt.text, got, ok, tt.want, tt.wantOK)
		}
	}
}

// messageReceiver records the requests a mock downstream service receives.
type messageReceiver struct {
	mu       sync.Mutex
	bodies   []string
	headers  []http.Header
	statuses []int // response status per call; 200 once exhausted
	server   *httptest.Server
}

func newMessageReceiver(t *testing.T, statuses ...int) *messageReceiver {
	t.Helper()
	m := &messageReceiver{statuses: statuses}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.bodies = append(m.bodies, string(body))
		m.headers = append(m.headers, r.Header.Clone())
		status := http.StatusOK
		if n := len(m.bodies); n <= len(m.statuses) {
			status = m.statuses[n-1]
		}
		m.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(m.server.Close)
	return m
}

func (m *messageReceiver) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

func newMessageGateway(t *testing.T, cfg *Config) *Gateway {
	t.Helper()
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"test_bot"}}`))
	}))
	t.Cleanup(telegram.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("mock-token", telegram.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	return &Gateway{Bot: bot, Config: cfg, Client: http.DefaultClient}
}

func messageUpdate(chatID string, text string) string {
	return `{"update_id":7,"message":{"message_id":3,"message_thread_id":42,` +
		`"from":{"id":5,"is_bot":false,"first_name":"U"},` +
		`"chat":{"id":` + chatID + `,"type":"private"},"date":1,"text":"` + text + `",` +
		`"future_field":{"kept":true}}}`
}

func TestMessageForwardedByCommandWithRawBodyAndSignature(t *testing.T) {
	status := newMessageReceiver(t)
	fallback := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{
		WebhookSecret: "s3cret",
		MessageRoutes: MessageRoutes{
			Commands: map[string]string{"status": status.server.URL},
			Default:  fallback.server.URL,
		},
	})

	raw := messageUpdate("10", "/status@test_bot now")
	gw.HandleRawUpdate([]byte(raw))

	if status.calls() != 1 || fallback.calls() != 0 {
		t.Fatalf("calls: status=%d default=%d, want 1 and 0", status.calls(), fallback.calls())
	}
	if status.bodies[0] != raw {
		t.Errorf("forwarded body changed:\n got %s\nwant %s", status.bodies[0], raw)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	mac.Write([]byte(raw))
	if got := status.headers[0].Get(HeaderGatewaySignature); got != hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("signature = %q", got)
	}
	h := status.headers[0]
	if h.Get(HeaderCorrelationID) == "" || h.Get(HeaderRequestID) == "" {
		t.Errorf("missing correlation headers: %v", h)
	}
	if h.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", h.Get("Content-Type"))
	}
}

func TestMessageFallsBackToDefault(t *testing.T) {
	status := newMessageReceiver(t)
	fallback := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{MessageRoutes: MessageRoutes{
		Commands: map[string]string{"status": status.server.URL},
		Default:  fallback.server.URL,
	}})

	for _, text := range []string{"/status@other_bot", "/unknown", "hello"} {
		gw.HandleRawUpdate([]byte(messageUpdate("10", text)))
	}

	if status.calls() != 0 || fallback.calls() != 3 {
		t.Fatalf("calls: status=%d default=%d, want 0 and 3", status.calls(), fallback.calls())
	}
}

func TestMessageWithoutRouteIsDropped(t *testing.T) {
	status := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{MessageRoutes: MessageRoutes{
		Commands: map[string]string{"status": status.server.URL},
	}})

	gw.HandleRawUpdate([]byte(messageUpdate("10", "hello")))

	if status.calls() != 0 {
		t.Fatalf("expected no forward, got %d", status.calls())
	}
}

func TestMessageFromOtherChatIsDropped(t *testing.T) {
	fallback := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{
		TelegramChatID: 10,
		MessageRoutes:  MessageRoutes{Default: fallback.server.URL},
	})

	gw.HandleRawUpdate([]byte(messageUpdate("11", "hello")))
	gw.HandleRawUpdate([]byte(messageUpdate("10", "hello")))

	if fallback.calls() != 1 {
		t.Fatalf("expected only the configured chat to be forwarded, got %d calls", fallback.calls())
	}
}

func TestMessageForwardRetriesServerErrorsButNotClientErrors(t *testing.T) {
	flaky := newMessageReceiver(t, http.StatusBadGateway, http.StatusOK)
	gw := newMessageGateway(t, &Config{MessageRoutes: MessageRoutes{Default: flaky.server.URL}})
	gw.HandleRawUpdate([]byte(messageUpdate("10", "hi")))
	if flaky.calls() != 2 {
		t.Errorf("5xx: expected 2 attempts, got %d", flaky.calls())
	}

	rejecting := newMessageReceiver(t, http.StatusBadRequest)
	gw = newMessageGateway(t, &Config{MessageRoutes: MessageRoutes{Default: rejecting.server.URL}})
	gw.HandleRawUpdate([]byte(messageUpdate("10", "hi")))
	if rejecting.calls() != 1 {
		t.Errorf("4xx: expected 1 attempt, got %d", rejecting.calls())
	}
}

func TestRawCallbackUpdateStillRoutesCallback(t *testing.T) {
	receiver := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{Routes: map[string]string{"rx": receiver.server.URL}})

	gw.HandleRawUpdate([]byte(`{"update_id":1,"callback_query":{"id":"cb","data":"rx:go","from":{"id":2}}}`))

	if receiver.calls() != 1 {
		t.Fatalf("expected callback forward, got %d calls", receiver.calls())
	}
	if !strings.Contains(receiver.bodies[0], `"callback_query_id":"cb"`) {
		t.Errorf("expected callback payload, got %s", receiver.bodies[0])
	}
}

func TestWebhookForwardsRawMessage(t *testing.T) {
	fallback := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{MessageRoutes: MessageRoutes{Default: fallback.server.URL}})

	raw := messageUpdate("10", "hello")
	rr := httptest.NewRecorder()
	gw.HandleWebhook(rr, httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(raw)))
	gw.WG.Wait()

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if fallback.calls() != 1 || fallback.bodies[0] != raw {
		t.Fatalf("expected raw webhook body forwarded, got %v", fallback.bodies)
	}
}

func TestFetchUpdatesRequestsAllowedUpdatesAndReturnsRaw(t *testing.T) {
	var form map[string]string
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getUpdates") {
			_ = r.ParseForm()
			form = map[string]string{
				"offset":          r.FormValue("offset"),
				"timeout":         r.FormValue("timeout"),
				"allowed_updates": r.FormValue("allowed_updates"),
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":5,"message":{"text":"a"}},{"update_id":6,"x":1}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"test_bot"}}`))
	}))
	defer telegram.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("mock-token", telegram.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	gw := &Gateway{Bot: bot, Config: &Config{}}

	updates, err := gw.fetchUpdates(5)
	if err != nil {
		t.Fatalf("fetchUpdates: %v", err)
	}
	if form["offset"] != "5" || form["timeout"] != "30" || form["allowed_updates"] != `["message","callback_query"]` {
		t.Errorf("getUpdates params = %v", form)
	}
	if len(updates) != 2 || updates[0].ID != 5 || updates[1].ID != 6 || string(updates[1].Raw) != `{"update_id":6,"x":1}` {
		t.Errorf("updates = %+v", updates)
	}
}

func TestRegisterWebhookSendsAllowedUpdates(t *testing.T) {
	var allowed string
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/setWebhook") {
			_ = r.ParseForm()
			allowed = r.FormValue("allowed_updates")
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"test_bot"}}`))
	}))
	defer telegram.Close()
	bot, err := tgbotapi.NewBotAPIWithClient("mock-token", telegram.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	gw := &Gateway{Bot: bot, Config: &Config{Mode: "webhook", WebhookURL: "https://example.com", WebhookPath: "/webhook"}}

	if err := gw.RegisterWebhook(); err != nil {
		t.Fatalf("RegisterWebhook: %v", err)
	}
	if allowed != `["message","callback_query"]` {
		t.Errorf("allowed_updates = %q", allowed)
	}
}
