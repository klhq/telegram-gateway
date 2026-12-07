package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearConfigEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"TELEGRAM_BOT_TOKEN",
		"TELEGRAM_BOT_TOKEN_FILE",
		"TELEGRAM_CHAT_ID",
		"PORT",
		"GATEWAY_API_KEY",
		"GATEWAY_API_KEY_FILE",
		"WEBHOOK_SECRET",
		"WEBHOOK_SECRET_FILE",
		"TELEGRAM_WEBHOOK_SECRET",
		"TELEGRAM_WEBHOOK_SECRET_FILE",
		"LOG_LEVEL",
		"GLOBAL_RATE_LIMIT",
		"CHAT_RATE_LIMIT",
		"COMB_ARB_URL",
		"BOOK_ARB_URL",
		"ROUTES_JSON",
		"ROUTES_FILE",
		"MESSAGE_ROUTES_JSON",
		"TELEGRAM_THREAD_ID",
		"DESTINATIONS_JSON",
		"ALLOWED_USER_IDS",
		"RATE_LIMIT_MAX_WAIT_SECONDS",
		"MODE",
		"WEBHOOK_URL",
		"WEBHOOK_PATH",
	} {
		t.Setenv(name, "")
	}
}

func TestLoadConfig(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")

	content := `{
		"telegram_bot_token": "test-token",
		"port": "9000",
		"routes": {
			"combo": "http://comb:8001/callback",
			"book": "http://book:8002/callback"
		}
	}`

	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if cfg.TelegramBotToken != "test-token" {
		t.Errorf("expected TelegramBotToken to be 'test-token', got '%s'", cfg.TelegramBotToken)
	}
	if cfg.Port != "9000" {
		t.Errorf("expected Port to be '9000', got '%s'", cfg.Port)
	}
	if cfg.Routes["combo"] != "http://comb:8001/callback" {
		t.Errorf("expected combo route, got '%s'", cfg.Routes["combo"])
	}
	if cfg.Routes["book"] != "http://book:8002/callback" {
		t.Errorf("expected book route, got '%s'", cfg.Routes["book"])
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")

	content := `{
		"telegram_bot_token": "test-token"
	}`

	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if cfg.Port != "8000" {
		t.Errorf("expected default Port '8000', got '%s'", cfg.Port)
	}
	if len(cfg.Routes) != 0 {
		t.Errorf("expected empty routes map, got %v", cfg.Routes)
	}
	if cfg.RateLimits.GlobalPerSecond != 30.0 {
		t.Errorf("expected default GlobalPerSecond 30.0, got %f", cfg.RateLimits.GlobalPerSecond)
	}
	if cfg.RateLimits.ChatPerSecond != 1.0 {
		t.Errorf("expected default ChatPerSecond 1.0, got %f", cfg.RateLimits.ChatPerSecond)
	}
	if cfg.LogLevel != "INFO" {
		t.Errorf("expected default LogLevel 'INFO', got '%s'", cfg.LogLevel)
	}
}

func TestLoadConfigMissingToken(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")

	content := `{
		"port": "8000"
	}`

	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}

	_, err := LoadConfig(configPath)
	if err == nil {
		t.Error("expected error when telegram_bot_token is missing")
	}
}

func TestLoadConfigFileNotFound(t *testing.T) {
	clearConfigEnvironment(t)
	_, err := LoadConfig("nonexistent_config.json")
	if err == nil {
		t.Error("expected error when config file does not exist")
	}
}

func TestLoadConfigTelegramBotTokenFileOverridesOtherSources(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	secretPath := filepath.Join(tempDir, "telegram_bot_token")

	if err := os.WriteFile(configPath, []byte(`{"telegram_bot_token":"json-token"}`), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	if err := os.WriteFile(secretPath, []byte("file-token\n"), 0600); err != nil {
		t.Fatalf("failed to write token secret: %v", err)
	}
	t.Setenv("TELEGRAM_BOT_TOKEN", "environment-token")
	t.Setenv("TELEGRAM_BOT_TOKEN_FILE", secretPath)

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.TelegramBotToken != "file-token" {
		t.Fatalf("expected file-backed token, got %q", cfg.TelegramBotToken)
	}
}

func TestLoadConfigOptionalSecretFilesOverrideOtherSources(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	apiKeyPath := filepath.Join(tempDir, "gateway_api_key")
	webhookSecretPath := filepath.Join(tempDir, "webhook_secret")

	content := `{"telegram_bot_token":"token","gateway_api_key":"json-key","webhook_secret":"json-secret"}`
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	if err := os.WriteFile(apiKeyPath, []byte("file-key\n"), 0600); err != nil {
		t.Fatalf("failed to write API key secret: %v", err)
	}
	if err := os.WriteFile(webhookSecretPath, []byte("file-secret\n"), 0600); err != nil {
		t.Fatalf("failed to write webhook secret: %v", err)
	}
	t.Setenv("GATEWAY_API_KEY", "environment-key")
	t.Setenv("GATEWAY_API_KEY_FILE", apiKeyPath)
	t.Setenv("WEBHOOK_SECRET", "environment-secret")
	t.Setenv("WEBHOOK_SECRET_FILE", webhookSecretPath)

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.GatewayAPIKey != "file-key" || cfg.WebhookSecret != "file-secret" {
		t.Fatalf("expected file-backed optional secrets, got API key %q and webhook secret %q", cfg.GatewayAPIKey, cfg.WebhookSecret)
	}
}

func TestLoadConfigEnvironmentOverridesJSON(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	content := `{
		"telegram_bot_token":"json-token",
		"telegram_chat_id":1,
		"port":"8000",
		"gateway_api_key":"json-key",
		"webhook_secret":"json-secret",
		"log_level":"INFO",
		"rate_limits":{"global_per_second":1,"chat_per_second":1}
	}`
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}

	t.Setenv("TELEGRAM_BOT_TOKEN", "environment-token")
	t.Setenv("TELEGRAM_CHAT_ID", "42")
	t.Setenv("PORT", "9000")
	t.Setenv("GATEWAY_API_KEY", "environment-key")
	t.Setenv("WEBHOOK_SECRET", "environment-secret")
	t.Setenv("LOG_LEVEL", "DEBUG")
	t.Setenv("GLOBAL_RATE_LIMIT", "12.5")
	t.Setenv("CHAT_RATE_LIMIT", "2.5")

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.TelegramBotToken != "environment-token" || cfg.TelegramChatID != 42 || cfg.Port != "9000" {
		t.Fatalf("expected core environment overrides, got %#v", cfg)
	}
	if cfg.GatewayAPIKey != "environment-key" || cfg.WebhookSecret != "environment-secret" || cfg.LogLevel != "DEBUG" {
		t.Fatalf("expected security and logging environment overrides, got %#v", cfg)
	}
	if cfg.RateLimits.GlobalPerSecond != 12.5 || cfg.RateLimits.ChatPerSecond != 2.5 {
		t.Fatalf("expected rate limit environment overrides, got %#v", cfg.RateLimits)
	}
}

func TestLoadConfigRoutesJSONOverridesJSONConfig(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	content := `{"telegram_bot_token":"token","routes":{"old":"http://old:8080/callback"}}`
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	t.Setenv("ROUTES_JSON", `{"strategy-a":"http://strategy-a:8080/callback"}`)

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if len(cfg.Routes) != 1 || cfg.Routes["strategy-a"] != "http://strategy-a:8080/callback" {
		t.Fatalf("expected ROUTES_JSON to replace config routes, got %#v", cfg.Routes)
	}
}

func TestLoadConfigRoutesFileOverridesJSONConfig(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	routesPath := filepath.Join(tempDir, "routes.json")
	if err := os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token","routes":{"old":"http://old:8080/callback"}}`), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	if err := os.WriteFile(routesPath, []byte(`{"strategy-b":"http://strategy-b:8080/callback"}`), 0600); err != nil {
		t.Fatalf("failed to write routes file: %v", err)
	}
	t.Setenv("ROUTES_FILE", routesPath)

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if len(cfg.Routes) != 1 || cfg.Routes["strategy-b"] != "http://strategy-b:8080/callback" {
		t.Fatalf("expected ROUTES_FILE to replace config routes, got %#v", cfg.Routes)
	}
}

func TestLoadConfigRejectsConflictingRouteSources(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token"}`), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	t.Setenv("ROUTES_JSON", `{}`)
	t.Setenv("ROUTES_FILE", filepath.Join(tempDir, "routes.json"))

	_, err := LoadConfig(configPath)
	if err == nil || !strings.Contains(err.Error(), "ROUTES_JSON and ROUTES_FILE") {
		t.Fatalf("expected conflicting route source error, got %v", err)
	}
}

func TestLoadConfigPreservesLegacyEnvironmentRoutes(t *testing.T) {
	clearConfigEnvironment(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "token")
	t.Setenv("COMB_ARB_URL", "http://combo:8080/callback")
	t.Setenv("BOOK_ARB_URL", "http://book:8080/callback")

	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.Routes["combo"] != "http://combo:8080/callback" || cfg.Routes["book"] != "http://book:8080/callback" {
		t.Fatalf("expected legacy environment routes, got %#v", cfg.Routes)
	}
}

func TestLoadConfigRejectsEmptySecretFileWithSourceName(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	secretPath := filepath.Join(tempDir, "telegram_bot_token")
	if err := os.WriteFile(configPath, []byte(`{}`), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	if err := os.WriteFile(secretPath, []byte("\n"), 0600); err != nil {
		t.Fatalf("failed to write empty secret file: %v", err)
	}
	t.Setenv("TELEGRAM_BOT_TOKEN_FILE", secretPath)

	_, err := LoadConfig(configPath)
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_BOT_TOKEN_FILE is empty") {
		t.Fatalf("expected source-specific empty secret error, got %v", err)
	}
}

func TestLoadConfigRejectsNonObjectRouteSources(t *testing.T) {
	clearConfigEnvironment(t)
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token"}`), 0600); err != nil {
		t.Fatalf("failed to write config test file: %v", err)
	}
	t.Setenv("ROUTES_JSON", "null")

	_, err := LoadConfig(configPath)
	if err == nil || !strings.Contains(err.Error(), "ROUTES_JSON must be a JSON object") {
		t.Fatalf("expected route object error, got %v", err)
	}
}

func TestLoadConfigReportsInvalidExternalSources(t *testing.T) {
	tests := []struct {
		name       string
		envName    string
		envValue   func(string) string
		writeValue string
		wantError  string
	}{
		{
			name:      "unreadable secret file",
			envName:   "TELEGRAM_BOT_TOKEN_FILE",
			envValue:  func(tempDir string) string { return filepath.Join(tempDir, "missing-secret") },
			wantError: "failed to read TELEGRAM_BOT_TOKEN_FILE",
		},
		{
			name:      "malformed routes JSON",
			envName:   "ROUTES_JSON",
			envValue:  func(string) string { return "{" },
			wantError: "failed to parse ROUTES_JSON",
		},
		{
			name:      "unreadable routes file",
			envName:   "ROUTES_FILE",
			envValue:  func(tempDir string) string { return filepath.Join(tempDir, "missing-routes.json") },
			wantError: "failed to read ROUTES_FILE",
		},
		{
			name:       "malformed routes file",
			envName:    "ROUTES_FILE",
			envValue:   func(tempDir string) string { return filepath.Join(tempDir, "routes.json") },
			writeValue: "{",
			wantError:  "failed to parse ROUTES_FILE",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearConfigEnvironment(t)
			tempDir := t.TempDir()
			configPath := filepath.Join(tempDir, "config.json")
			if err := os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token"}`), 0600); err != nil {
				t.Fatalf("failed to write config test file: %v", err)
			}
			sourceValue := test.envValue(tempDir)
			if test.writeValue != "" {
				if err := os.WriteFile(sourceValue, []byte(test.writeValue), 0600); err != nil {
					t.Fatalf("failed to write external source: %v", err)
				}
			}
			t.Setenv(test.envName, sourceValue)

			_, err := LoadConfig(configPath)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("expected error containing %q, got %v", test.wantError, err)
			}
		})
	}
}

func TestLoadConfigWebhook(t *testing.T) {
	t.Run("default mode is polling", func(t *testing.T) {
		clearConfigEnvironment(t)
		tempDir := t.TempDir()
		configPath := filepath.Join(tempDir, "config.json")
		_ = os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token"}`), 0600)
		cfg, err := LoadConfig(configPath)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Mode != "polling" {
			t.Errorf("expected mode 'polling', got %q", cfg.Mode)
		}
	})

	t.Run("webhook mode requires webhook_url", func(t *testing.T) {
		clearConfigEnvironment(t)
		tempDir := t.TempDir()
		configPath := filepath.Join(tempDir, "config.json")
		_ = os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token", "mode":"webhook"}`), 0600)
		_, err := LoadConfig(configPath)
		if err == nil || !strings.Contains(err.Error(), "webhook_url is required") {
			t.Fatalf("expected error for missing webhook_url, got %v", err)
		}
	})

	t.Run("valid webhook mode configuration", func(t *testing.T) {
		clearConfigEnvironment(t)
		tempDir := t.TempDir()
		configPath := filepath.Join(tempDir, "config.json")
		_ = os.WriteFile(configPath, []byte(`{"telegram_bot_token":"token", "mode":"webhook", "webhook_url":"https://example.com"}`), 0600)
		cfg, err := LoadConfig(configPath)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Mode != "webhook" {
			t.Errorf("expected mode 'webhook', got %q", cfg.Mode)
		}
		if cfg.WebhookPath != "/webhook" {
			t.Errorf("expected default WebhookPath '/webhook', got %q", cfg.WebhookPath)
		}
	})
}

func TestLoadConfigMessageRoutes(t *testing.T) {
	clearConfigEnvironment(t)
	configPath := filepath.Join(t.TempDir(), "config.json")
	content := `{"telegram_bot_token":"token","message_routes":{"commands":{"status":"http://a:8080/messages"},"default":"http://b:8080/messages"}}`
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.MessageRoutes.Commands["status"] != "http://a:8080/messages" || cfg.MessageRoutes.Default != "http://b:8080/messages" {
		t.Fatalf("unexpected message routes: %#v", cfg.MessageRoutes)
	}
}

func TestLoadConfigMessageRoutesJSONOverridesJSONConfig(t *testing.T) {
	clearConfigEnvironment(t)
	configPath := filepath.Join(t.TempDir(), "config.json")
	content := `{"telegram_bot_token":"token","message_routes":{"commands":{"old":"http://old:8080/m"},"default":"http://old:8080/m"}}`
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MESSAGE_ROUTES_JSON", `{"commands":{"status":"http://new:8080/m"}}`)

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if len(cfg.MessageRoutes.Commands) != 1 || cfg.MessageRoutes.Commands["status"] != "http://new:8080/m" || cfg.MessageRoutes.Default != "" {
		t.Fatalf("expected MESSAGE_ROUTES_JSON to replace message routes, got %#v", cfg.MessageRoutes)
	}
}

func TestLoadConfigRejectsInvalidMessageRoutes(t *testing.T) {
	tests := map[string]string{
		"hyphenated command": `{"commands":{"strategy-a":"http://a/m"}}`,
		"uppercase command":  `{"commands":{"Status":"http://a/m"}}`,
		"empty command":      `{"commands":{"":"http://a/m"}}`,
		"long command":       `{"commands":{"` + strings.Repeat("a", 33) + `":"http://a/m"}}`,
		"empty command URL":  `{"commands":{"status":""}}`,
		"not an object":      `null`,
		"invalid JSON":       `{`,
	}
	for name, routes := range tests {
		t.Run(name, func(t *testing.T) {
			clearConfigEnvironment(t)
			t.Setenv("TELEGRAM_BOT_TOKEN", "token")
			t.Setenv("MESSAGE_ROUTES_JSON", routes)
			if _, err := LoadConfig(filepath.Join(t.TempDir(), "missing.json")); err == nil {
				t.Fatal("expected LoadConfig to fail")
			}
		})
	}
}

func TestLoadConfigMaxWaitSeconds(t *testing.T) {
	clearConfigEnvironment(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "token")
	missing := filepath.Join(t.TempDir(), "missing.json")

	cfg, err := LoadConfig(missing)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if got := cfg.RateLimits.maxWait(); got != 5*time.Second {
		t.Errorf("default max wait = %v, want 5s", got)
	}

	t.Setenv("RATE_LIMIT_MAX_WAIT_SECONDS", "0")
	cfg, err = LoadConfig(missing)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if got := cfg.RateLimits.maxWait(); got != 0 {
		t.Errorf("max wait = %v, want 0", got)
	}

	for _, bad := range []string{"-1", "9", "12.5"} {
		t.Setenv("RATE_LIMIT_MAX_WAIT_SECONDS", bad)
		if _, err := LoadConfig(missing); err == nil {
			t.Errorf("expected RATE_LIMIT_MAX_WAIT_SECONDS=%s to fail", bad)
		}
	}
}
