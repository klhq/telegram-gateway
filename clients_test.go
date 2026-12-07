package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestAuthenticateResolvesClient(t *testing.T) {
	cfg := &Config{
		GatewayAPIKey: "legacy-key",
		ClientKeys:    map[string]string{"btc-quant": "quant-key", "notify": "notify-key"},
	}
	tests := []struct {
		header     string
		wantClient string
		wantOK     bool
	}{
		{"Bearer quant-key", "btc-quant", true},
		{"Bearer notify-key", "notify", true},
		{"Bearer legacy-key", "legacy", true},
		{"Bearer quant-key-but-longer", "", false},
		{"Bearer ", "", false},
		{"quant-key", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		client, ok := authenticate(cfg, tt.header)
		if client != tt.wantClient || ok != tt.wantOK {
			t.Errorf("authenticate(%q) = (%q, %v), want (%q, %v)", tt.header, client, ok, tt.wantClient, tt.wantOK)
		}
	}
}

func TestAuthenticateWithOnlyClientKeys(t *testing.T) {
	cfg := &Config{ClientKeys: map[string]string{"notify": "notify-key"}}
	if client, ok := authenticate(cfg, "Bearer notify-key"); !ok || client != "notify" {
		t.Errorf("client key: got (%q, %v)", client, ok)
	}
	// With no legacy key an empty bearer must not match the empty legacy key.
	if _, ok := authenticate(cfg, "Bearer "); ok {
		t.Error("empty bearer token authenticated")
	}
	if _, ok := authenticate(cfg, ""); ok {
		t.Error("missing header authenticated")
	}
}

func TestAuthenticateWithoutAnyKeyIsLegacy(t *testing.T) {
	if client, ok := authenticate(&Config{}, ""); !ok || client != "legacy" {
		t.Errorf("got (%q, %v), want (legacy, true)", client, ok)
	}
}

func TestSendRecordsClientInMetricsAndLogs(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	gw, _ := newSendGateway(t, &Config{
		GatewayAPIKey: "legacy-key",
		ClientKeys:    map[string]string{"metrics-client": "client-key"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: nope"}`))
	})
	handler := gw.Routes()

	send := func(key string) int {
		req := httptest.NewRequest(http.MethodPost, "/send", strings.NewReader(`{"chat_id":42,"text":"hi"}`)).WithContext(context.Background())
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code
	}

	clientBefore := testutil.ToFloat64(metricSendRequests.WithLabelValues("400", "metrics-client", "send"))
	legacyBefore := testutil.ToFloat64(metricSendRequests.WithLabelValues("400", "legacy", "send"))
	unauthBefore := testutil.ToFloat64(metricSendRequests.WithLabelValues("401", "unauthenticated", "send"))

	if code := send("client-key"); code != http.StatusBadRequest {
		t.Fatalf("client send: status %d", code)
	}
	if code := send("legacy-key"); code != http.StatusBadRequest {
		t.Fatalf("legacy send: status %d", code)
	}
	if code := send("wrong"); code != http.StatusUnauthorized {
		t.Fatalf("wrong key: status %d", code)
	}

	if got := testutil.ToFloat64(metricSendRequests.WithLabelValues("400", "metrics-client", "send")) - clientBefore; got != 1 {
		t.Errorf("client 400 count delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(metricSendRequests.WithLabelValues("400", "legacy", "send")) - legacyBefore; got != 1 {
		t.Errorf("legacy 400 count delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(metricSendRequests.WithLabelValues("401", "unauthenticated", "send")) - unauthBefore; got != 1 {
		t.Errorf("unauthenticated 401 count delta = %v, want 1", got)
	}
	if !strings.Contains(logs.String(), `"client":"metrics-client"`) {
		t.Errorf("send log lacks the client: %s", logs.String())
	}
}

func TestCheckAuthMode(t *testing.T) {
	tests := []struct {
		name     string
		cfg      Config
		insecure bool
		wantErr  bool
	}{
		{"legacy key", Config{GatewayAPIKey: "k"}, false, false},
		{"clients only", Config{ClientKeys: map[string]string{"a": "k"}}, false, false},
		{"no keys", Config{}, false, true},
		{"no keys in insecure mode", Config{}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkAuthMode(&tt.cfg, tt.insecure)
			if (err != nil) != tt.wantErr {
				t.Errorf("checkAuthMode() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigClients(t *testing.T) {
	clearConfigEnvironment(t)
	keyFile := filepath.Join(t.TempDir(), "notify.key")
	if err := os.WriteFile(keyFile, []byte("notify-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUANT_KEY", "quant-key")
	path := writeConfig(t, `{"telegram_bot_token":"t","gateway_api_key":"legacy-key","clients":{
		"btc-quant":{"api_key_env":"QUANT_KEY"},
		"notify":{"api_key_file":"`+keyFile+`"}}}`)

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.ClientKeys["btc-quant"] != "quant-key" || cfg.ClientKeys["notify"] != "notify-key" || len(cfg.ClientKeys) != 2 {
		t.Fatalf("ClientKeys = %v", cfg.ClientKeys)
	}
}

func TestLoadConfigRejectsInvalidClients(t *testing.T) {
	tests := map[string]string{
		"both sources":       `{"a":{"api_key_env":"K1","api_key_file":"/x"}}`,
		"no source":          `{"a":{}}`,
		"unset env":          `{"a":{"api_key_env":"UNSET_CLIENT_KEY"}}`,
		"missing file":       `{"a":{"api_key_file":"/nonexistent/key"}}`,
		"uppercase name":     `{"Notify":{"api_key_env":"K1"}}`,
		"reserved legacy":    `{"legacy":{"api_key_env":"K1"}}`,
		"reserved unauth":    `{"unauthenticated":{"api_key_env":"K1"}}`,
		"duplicate keys":     `{"a":{"api_key_env":"K1"},"b":{"api_key_env":"K1_COPY"}}`,
		"equals legacy key":  `{"a":{"api_key_env":"LEGACY_COPY"}}`,
		"name starts with -": `{"-a":{"api_key_env":"K1"}}`,
	}
	for name, clients := range tests {
		t.Run(name, func(t *testing.T) {
			clearConfigEnvironment(t)
			t.Setenv("K1", "same")
			t.Setenv("K1_COPY", "same")
			t.Setenv("LEGACY_COPY", "legacy-key")
			path := writeConfig(t, `{"telegram_bot_token":"t","gateway_api_key":"legacy-key","clients":`+clients+`}`)
			if _, err := LoadConfig(path); err == nil {
				t.Fatal("expected LoadConfig to fail")
			}
		})
	}
}
