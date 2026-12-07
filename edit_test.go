package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func routedEdit(gw *Gateway, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/edit", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	rr := httptest.NewRecorder()
	gw.Routes().ServeHTTP(rr, req)
	return rr
}

func telegramEditOK(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":9,"chat":{"id":42,"type":"private"},"date":1}}`))
}

func TestEditCallsEditMessageText(t *testing.T) {
	logs := captureLogs(t, "edit")
	tg := &capturingTelegram{}
	gw, _ := newSendGateway(t, &Config{ClientKeys: map[string]string{"comb-arb": "k"}}, tg.handler)
	before := testutil.ToFloat64(metricSendRequests.WithLabelValues("200", "comb-arb", "edit"))

	rr := routedEdit(gw, "k", `{"chat_id":42,"message_id":9,"text":"`+secretText+`","parse_mode":"HTML",
		"reply_markup":{"inline_keyboard":[[{"text":"x","callback_data":"a:b"}]]}}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var resp EditResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || !resp.OK || resp.MessageID != 9 {
		t.Errorf("response = %s", rr.Body)
	}

	form := tg.last(t)
	if form["method"] != "editMessageText" || form["chat_id"] != "42" || form["message_id"] != "9" ||
		form["text"] != secretText || form["parse_mode"] != "HTML" || !strings.Contains(form["reply_markup"], "a:b") {
		t.Errorf("Telegram got %v", form)
	}

	lines := logs()
	if len(lines) != 1 {
		t.Fatalf("want one edit line, got %v", lines)
	}
	line := lines[0]
	if line["client"] != "comb-arb" || line["status"] != float64(200) || line["message_id"] != float64(9) ||
		line["chat_id"] != float64(42) || line["text_length"] != float64(len(secretText)) {
		t.Errorf("edit line = %v", line)
	}
	assertNoText(t, line)
	if got := testutil.ToFloat64(metricSendRequests.WithLabelValues("200", "comb-arb", "edit")) - before; got != 1 {
		t.Errorf("edit metric delta = %v", got)
	}
}

func TestEditNotModifiedIsSuccess(t *testing.T) {
	gw, _ := newSendGateway(t, &Config{GatewayAPIKey: "k"}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content and reply markup are exactly the same"}`))
	})
	if rr := routedEdit(gw, "k", `{"chat_id":42,"message_id":9,"text":"same"}`); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
}

func TestEditFailures(t *testing.T) {
	telegram400 := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`))
	}
	tests := []struct {
		name     string
		cfg      *Config
		telegram http.HandlerFunc
		body     string
		want     int
		wantBody string
	}{
		{"telegram rejects", &Config{GatewayAPIKey: "k"}, telegram400, `{"chat_id":42,"message_id":9,"text":"x"}`, 400, "message to edit not found"},
		{"missing chat", &Config{GatewayAPIKey: "k"}, telegramEditOK, `{"message_id":9,"text":"x"}`, 400, "chat_id is required"},
		{"missing message", &Config{GatewayAPIKey: "k"}, telegramEditOK, `{"chat_id":42,"text":"x"}`, 400, "message_id is required"},
		{"missing text", &Config{GatewayAPIKey: "k"}, telegramEditOK, `{"chat_id":42,"message_id":9}`, 400, "text is required"},
		{"bad parse mode", &Config{GatewayAPIKey: "k"}, telegramEditOK, `{"chat_id":42,"message_id":9,"text":"x","parse_mode":"rtf"}`, 400, "unsupported parse_mode"},
		{"chat not allowed", groupConfig(), telegramEditOK, `{"chat_id":42,"message_id":9,"text":"x"}`, 403, "is not allowed"},
		{"allowed group", groupConfig(), telegramEditOK, `{"chat_id":-1004301358956,"message_id":9,"text":"x"}`, 200, `"ok":true`},
		{"rate limited", &Config{GatewayAPIKey: "k", RateLimits: RateLimits{ChatPerSecond: 0.001, MaxWaitSeconds: floatPtr(0)}}, telegramEditOK,
			`{"chat_id":42,"message_id":9,"text":"x"}`, 429, "Rate limit exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gw, calls := newSendGateway(t, tt.cfg, tt.telegram)
			if tt.want == http.StatusTooManyRequests {
				for i := 0; i < 3; i++ {
					routedEdit(gw, "k", tt.body)
				}
			}
			before := calls.Load()
			rr := routedEdit(gw, "k", tt.body)
			if rr.Code != tt.want || !strings.Contains(rr.Body.String(), tt.wantBody) {
				t.Fatalf("got %d %s, want %d containing %q", rr.Code, rr.Body, tt.want, tt.wantBody)
			}
			if tt.want == http.StatusForbidden && calls.Load() != before {
				t.Error("a refused edit reached Telegram")
			}
		})
	}
}
