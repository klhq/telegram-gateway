package main

import (
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestPublicConfigSchema(t *testing.T) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	schema, err := compiler.Compile("config.schema.json")
	if err != nil {
		t.Fatalf("compile config schema: %v", err)
	}

	tests := []struct {
		name    string
		config  string
		wantErr bool
	}{
		{
			name:   "secret-free production config",
			config: `{"port":"8000","routes":{"strategy-a":"http://strategy-a:8080/callback"}}`,
		},
		{
			name:   "legacy config with inline secrets",
			config: `{"telegram_bot_token":"token","gateway_api_key":"key","webhook_secret":"secret"}`,
		},
		{
			name:   "message routes",
			config: `{"message_routes":{"commands":{"status":"http://a:8080/messages"},"default":"http://b:8080/messages"}}`,
		},
		{
			name:    "message route command with hyphen",
			config:  `{"message_routes":{"commands":{"strategy-a":"http://a:8080/messages"}}}`,
			wantErr: true,
		},
		{
			name:    "unknown message_routes field",
			config:  `{"message_routes":{"fallback":"http://a:8080/messages"}}`,
			wantErr: true,
		},
		{
			name:   "rate limit max wait",
			config: `{"rate_limits":{"max_wait_seconds":0}}`,
		},
		{
			name:    "rate limit max wait at the request deadline",
			config:  `{"rate_limits":{"max_wait_seconds":9}}`,
			wantErr: true,
		},
		{
			name:   "clients",
			config: `{"clients":{"btc-quant":{"api_key_env":"QUANT_KEY"},"notify":{"api_key_file":"/run/secrets/notify"}}}`,
		},
		{
			name:    "client with two key sources",
			config:  `{"clients":{"a":{"api_key_env":"K","api_key_file":"/k"}}}`,
			wantErr: true,
		},
		{
			name:    "client with an inline key",
			config:  `{"clients":{"a":{"api_key":"secret"}}}`,
			wantErr: true,
		},
		{
			name:    "reserved client name",
			config:  `{"clients":{"legacy":{"api_key_env":"K"}}}`,
			wantErr: true,
		},
		{
			name:   "webhook mode",
			config: `{"mode":"webhook","webhook_url":"https://gateway.example.com","webhook_path":"/tg"}`,
		},
		{
			name:    "unknown mode",
			config:  `{"mode":"push"}`,
			wantErr: true,
		},
		{
			name:    "unknown property",
			config:  `{"telegram_bot_token":"token","unknown":true}`,
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			instance, err := jsonschema.UnmarshalJSON(strings.NewReader(test.config))
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			err = schema.Validate(instance)
			if test.wantErr && err == nil {
				t.Fatal("expected schema validation error")
			}
			if !test.wantErr && err != nil {
				t.Fatalf("unexpected schema validation error: %v", err)
			}
		})
	}
}
