package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// captureSendLogs routes slog to a buffer and returns a function that
// decodes the "send" lines written so far.
func captureSendLogs(t *testing.T) func() []map[string]any {
	t.Helper()
	return captureLogs(t, "send")
}

// captureLogs routes slog to a buffer and returns a function that decodes
// the lines with the given msg written so far.
func captureLogs(t *testing.T, msg string) func() []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(newLogHandler(&buf, slog.LevelDebug)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return func() []map[string]any {
		var lines []map[string]any
		for _, raw := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == msg {
				lines = append(lines, line)
			}
		}
		return lines
	}
}

func routedSend(gw *Gateway, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/send", strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rr := httptest.NewRecorder()
	gw.Routes().ServeHTTP(rr, req)
	return rr
}

const secretText = "the quick secret payload"

func onlySendLine(t *testing.T, lines []map[string]any) map[string]any {
	t.Helper()
	if len(lines) != 1 {
		t.Fatalf("want exactly one send line, got %d: %v", len(lines), lines)
	}
	return lines[0]
}

func assertNoText(t *testing.T, line map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(line)
	if strings.Contains(string(raw), "secret payload") || strings.Contains(string(raw), "inline_keyboard") {
		t.Errorf("log line leaks message content: %s", raw)
	}
}

func TestDeliveryLogOnSuccess(t *testing.T) {
	logs := captureSendLogs(t)
	gw, _ := newSendGateway(t, &Config{ClientKeys: map[string]string{"notify": "k"}}, telegramOK)

	rr := routedSend(gw, "k", `{"chat_id":42,"message_thread_id":7,"parse_mode":"HTML","text":"`+secretText+`",
		"reply_markup":{"inline_keyboard":[[{"text":"x","callback_data":"a:b"}]]}}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}

	line := onlySendLine(t, logs())
	want := map[string]any{
		"level": "INFO", "client": "notify", "status": float64(200), "chat_id": float64(42),
		"message_thread_id": float64(7), "message_id": float64(9), "text_length": float64(len(secretText)),
		"parse_mode": "HTML",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %v, want %v", k, line[k], v)
		}
	}
	for _, k := range []string{"correlation_id", "duration_ms"} {
		if _, ok := line[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
	if _, ok := line["error"]; ok {
		t.Errorf("success line has error: %v", line["error"])
	}
	assertNoText(t, line)
}

func TestDeliveryLogOnFailures(t *testing.T) {
	telegram400 := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities"}`))
	}
	tests := []struct {
		name       string
		cfg        *Config
		telegram   http.HandlerFunc
		key        string
		body       string
		warmup     int
		deadline   time.Duration
		wantStatus int
		wantLevel  string
		wantError  string
		wantClient string
		wantChat   bool
	}{
		{"telegram rejects", &Config{GatewayAPIKey: "k"}, telegram400, "k", `{"chat_id":42,"text":"` + secretText + `"}`,
			0, 0, 400, "INFO", "can't parse entities", "legacy", true},
		{"gateway rate limit", &Config{GatewayAPIKey: "k", RateLimits: RateLimits{ChatPerSecond: 0.1, MaxWaitSeconds: floatPtr(0)}},
			telegramOK, "k", `{"chat_id":42,"text":"` + secretText + `"}`, 3, 0, 429, "WARN", "Rate limit exceeded", "legacy", true},
		{"telegram timeout", &Config{GatewayAPIKey: "k"}, nil,
			"k", `{"chat_id":42,"text":"` + secretText + `"}`, 0, 50 * time.Millisecond, 504, "ERROR", "may have been delivered", "legacy", true},
		{"wrong key", &Config{GatewayAPIKey: "k"}, telegramOK, "wrong", `{"chat_id":42,"text":"` + secretText + `"}`,
			0, 0, 401, "INFO", "Unauthorized", "unauthenticated", false},
		{"invalid JSON", &Config{GatewayAPIKey: "k"}, telegramOK, "k", `{"chat_id":`, 0, 0, 400, "INFO", "Invalid JSON payload", "legacy", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.deadline > 0 {
				previous := sendDeadline
				sendDeadline = tt.deadline
				t.Cleanup(func() { sendDeadline = previous })
			}
			telegram := tt.telegram
			if telegram == nil {
				// Stall until the test ends. The handler never reads its body, so
				// the server cannot see the client leave; the release must run
				// before the server's own cleanup, hence registered after it.
				release := make(chan struct{})
				telegram = func(http.ResponseWriter, *http.Request) { <-release }
				defer close(release)
			}
			gw, _ := newSendGateway(t, tt.cfg, telegram)
			for i := 0; i < tt.warmup; i++ {
				routedSend(gw, tt.key, `{"chat_id":42,"text":"warm"}`)
			}
			logs := captureSendLogs(t)

			rr := routedSend(gw, tt.key, tt.body)
			if rr.Code != tt.wantStatus {
				t.Fatalf("status %d, want %d: %s", rr.Code, tt.wantStatus, rr.Body)
			}

			line := onlySendLine(t, logs())
			if line["level"] != tt.wantLevel {
				t.Errorf("level = %v, want %s", line["level"], tt.wantLevel)
			}
			if line["status"] != float64(tt.wantStatus) {
				t.Errorf("status field = %v", line["status"])
			}
			if line["client"] != tt.wantClient {
				t.Errorf("client = %v, want %s", line["client"], tt.wantClient)
			}
			if e, _ := line["error"].(string); !strings.Contains(e, tt.wantError) {
				t.Errorf("error = %q, want it to contain %q", e, tt.wantError)
			}
			if _, ok := line["chat_id"]; ok != tt.wantChat {
				t.Errorf("chat_id present = %v, want %v", ok, tt.wantChat)
			}
			if _, ok := line["message_id"]; ok {
				t.Errorf("failure line has message_id")
			}
			assertNoText(t, line)
		})
	}
}
