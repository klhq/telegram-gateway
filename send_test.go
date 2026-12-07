package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// newSendGateway starts a mock Telegram API whose sendMessage is served by
// sendMessage, and returns a gateway pointed at it plus a sendMessage call counter.
func newSendGateway(t *testing.T, cfg *Config, sendMessage http.HandlerFunc) (*Gateway, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") || strings.HasSuffix(r.URL.Path, "/editMessageText") {
			calls.Add(1)
			sendMessage(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"test_bot"}}`))
	}))
	t.Cleanup(telegram.Close)
	endpoint := telegram.URL + "/bot%s/%s"
	bot, err := tgbotapi.NewBotAPIWithClient("123:mock-token", endpoint, http.DefaultClient)
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	return &Gateway{Bot: bot, Config: cfg, Client: http.DefaultClient, APIEndpoint: endpoint}, calls
}

func telegramOK(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":9,"chat":{"id":42,"type":"private"},"date":1}}`))
}

func postSend(gw *Gateway, ctx context.Context) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/send", strings.NewReader(`{"chat_id":42,"text":"hi"}`)).WithContext(ctx)
	rr := httptest.NewRecorder()
	gw.HandleSend(rr, req)
	return rr
}

func floatPtr(v float64) *float64 { return &v }

func TestSendMapsTelegramErrors(t *testing.T) {
	tests := []struct {
		name           string
		telegramStatus int
		telegramBody   string
		wantStatus     int
		wantRetryAfter string
		wantError      string
	}{
		{"bad request", 400, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: bad"}`, 400, "", "Bad Request: can't parse entities: bad"},
		{"forbidden", 403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, 403, "", "Forbidden: bot was blocked by the user"},
		{"too many requests", 429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`, 429, "7", "Too Many Requests: retry after 7"},
		{"unauthorized token", 401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`, 502, "", "Unauthorized"},
		{"not found", 404, `{"ok":false,"error_code":404,"description":"Not Found"}`, 502, "", "Not Found"},
		{"server error", 500, `{"ok":false,"error_code":500,"description":"Internal Server Error"}`, 502, "", "Internal Server Error"},
		{"not JSON", 502, `<html>bad gateway</html>`, 502, "", ""},
		{"description carrying a token", 400, `{"ok":false,"error_code":400,"description":"Bad Request: bot123:secret-token leaked"}`, 400, "", "bot<redacted>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw, _ := newSendGateway(t, &Config{}, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.telegramStatus)
				_, _ = w.Write([]byte(tt.telegramBody))
			})

			rr := postSend(gw, context.Background())

			if rr.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rr.Code, tt.wantStatus, rr.Body)
			}
			if got := rr.Header().Get("Retry-After"); got != tt.wantRetryAfter {
				t.Errorf("Retry-After = %q, want %q", got, tt.wantRetryAfter)
			}
			var body ErrorResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body.Error == "" {
				t.Fatalf("expected JSON error body, got %s", rr.Body)
			}
			if !strings.Contains(body.Error, tt.wantError) {
				t.Errorf("error = %q, want it to contain %q", body.Error, tt.wantError)
			}
			if strings.Contains(body.Error, "secret-token") || strings.Contains(body.Error, "mock-token") {
				t.Errorf("error leaks a token: %q", body.Error)
			}
		})
	}
}

func TestSendTransportFailureReturns502(t *testing.T) {
	gw, _ := newSendGateway(t, &Config{}, telegramOK)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	gw.APIEndpoint = closed.URL + "/bot%s/%s"

	rr := postSend(gw, context.Background())

	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body %s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), "mock-token") {
		t.Errorf("body leaks the token: %s", rr.Body)
	}
}

func TestSendDeadlineReturns504(t *testing.T) {
	previous := sendDeadline
	sendDeadline = 50 * time.Millisecond
	t.Cleanup(func() { sendDeadline = previous })

	release := make(chan struct{})
	gw, _ := newSendGateway(t, &Config{}, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		telegramOK(w, r)
	})
	defer close(release)

	rr := postSend(gw, context.Background())

	if rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504; body %s", rr.Code, rr.Body)
	}
	if !strings.Contains(rr.Body.String(), "may have been delivered") {
		t.Errorf("expected an unknown-outcome message, got %s", rr.Body)
	}
}

func TestSendFailsFastWhenRateLimited(t *testing.T) {
	// One message per 10s per chat with a burst of 3, and no waiting.
	gw, calls := newSendGateway(t, &Config{RateLimits: RateLimits{ChatPerSecond: 0.1, MaxWaitSeconds: floatPtr(0)}}, telegramOK)

	for i := 0; i < 3; i++ {
		if rr := postSend(gw, context.Background()); rr.Code != http.StatusOK {
			t.Fatalf("send %d: status = %d", i, rr.Code)
		}
	}
	first := postSend(gw, context.Background())
	second := postSend(gw, context.Background())

	for _, rr := range []*httptest.ResponseRecorder{first, second} {
		if rr.Code != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", rr.Code)
		}
		retryAfter, err := strconv.Atoi(rr.Header().Get("Retry-After"))
		// A refused request must not consume budget, so the wait stays near 10s
		// instead of growing with every refusal.
		if err != nil || retryAfter < 1 || retryAfter > 10 {
			t.Errorf("Retry-After = %q, want 1..10", rr.Header().Get("Retry-After"))
		}
	}
	if calls.Load() != 3 {
		t.Errorf("Telegram called %d times, want 3", calls.Load())
	}
}

func TestSendWaitsWithinMaxWait(t *testing.T) {
	gw, calls := newSendGateway(t, &Config{RateLimits: RateLimits{ChatPerSecond: 10, MaxWaitSeconds: floatPtr(1)}}, telegramOK)

	for i := 0; i < 4; i++ {
		if rr := postSend(gw, context.Background()); rr.Code != http.StatusOK {
			t.Fatalf("send %d: status = %d, want 200", i, rr.Code)
		}
	}
	if calls.Load() != 4 {
		t.Errorf("Telegram called %d times, want 4", calls.Load())
	}
}

func TestSendClientDisconnectWhileWaitingSendsNothing(t *testing.T) {
	gw, calls := newSendGateway(t, &Config{RateLimits: RateLimits{ChatPerSecond: 0.5, MaxWaitSeconds: floatPtr(5)}}, telegramOK)
	for i := 0; i < 3; i++ {
		postSend(gw, context.Background())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	postSend(gw, ctx)
	time.Sleep(100 * time.Millisecond)

	if calls.Load() != 3 {
		t.Errorf("Telegram called %d times, want 3", calls.Load())
	}
}
