package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
)

const (
	// legacyClient names callers that authenticate with GATEWAY_API_KEY.
	legacyClient = "legacy"
	// unauthenticatedClient labels requests that failed authentication.
	unauthenticatedClient = "unauthenticated"
)

var clientNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ClientConfig says where one client's API key comes from.
type ClientConfig struct {
	APIKeyEnv  string `json:"api_key_env,omitempty"`
	APIKeyFile string `json:"api_key_file,omitempty"`
}

// loadClientKeys reads each client's key from its source and validates
// names and keys. It returns client name to key.
func loadClientKeys(clients map[string]ClientConfig, legacyKey string) (map[string]string, error) {
	keys := make(map[string]string, len(clients))
	owners := map[string]string{}
	if legacyKey != "" {
		owners[legacyKey] = legacyClient
	}

	names := make([]string, 0, len(clients))
	for name := range clients {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		client := clients[name]
		if !clientNamePattern.MatchString(name) || name == legacyClient || name == unauthenticatedClient {
			return nil, fmt.Errorf("clients: %q is not a valid client name", name)
		}
		key, err := client.readKey()
		if err != nil {
			return nil, fmt.Errorf("clients.%s: %w", name, err)
		}
		if owner, taken := owners[key]; taken {
			return nil, fmt.Errorf("clients.%s: key is already used by %s", name, owner)
		}
		owners[key] = name
		keys[name] = key
	}
	return keys, nil
}

func (c ClientConfig) readKey() (string, error) {
	var key string
	switch {
	case c.APIKeyEnv != "" && c.APIKeyFile != "":
		return "", errors.New("set only one of api_key_env and api_key_file")
	case c.APIKeyEnv != "":
		key = os.Getenv(c.APIKeyEnv)
		if key == "" {
			return "", fmt.Errorf("environment variable %s is unset or empty", c.APIKeyEnv)
		}
	case c.APIKeyFile != "":
		data, err := os.ReadFile(c.APIKeyFile)
		if err != nil {
			return "", fmt.Errorf("read api_key_file: %w", err)
		}
		key = strings.TrimSpace(string(data))
		if key == "" {
			return "", fmt.Errorf("api_key_file %s is empty", c.APIKeyFile)
		}
	default:
		return "", errors.New("set api_key_env or api_key_file")
	}
	return key, nil
}

// checkAuthMode refuses to run /send without any key unless insecure
// development mode is on.
func checkAuthMode(cfg *Config, insecure bool) error {
	if cfg.GatewayAPIKey != "" || len(cfg.ClientKeys) > 0 || insecure {
		return nil
	}
	return errors.New("no API key is configured: set GATEWAY_API_KEY or configure clients, or set INSECURE_DEV_MODE=true for local development")
}

// authenticate resolves an Authorization header to a client name. With no
// key configured every request is the legacy client. Every configured key
// is compared on each call, in constant time over equal-length digests, so
// timing does not reveal which key matched or how long it is.
func authenticate(cfg *Config, authorization string) (string, bool) {
	if cfg.GatewayAPIKey == "" && len(cfg.ClientKeys) == 0 {
		return legacyClient, true
	}
	token, hasBearer := strings.CutPrefix(authorization, "Bearer ")
	if !hasBearer || token == "" {
		return "", false
	}
	digest := sha256.Sum256([]byte(token))

	matched := ""
	check := func(name, key string) {
		if key == "" {
			return
		}
		want := sha256.Sum256([]byte(key))
		if subtle.ConstantTimeCompare(digest[:], want[:]) == 1 && matched == "" {
			matched = name
		}
	}
	check(legacyClient, cfg.GatewayAPIKey)
	for name, key := range cfg.ClientKeys {
		check(name, key)
	}
	return matched, matched != ""
}

type clientContextKey struct{}

// clientFrom returns the client requireAuth attached to ctx.
func clientFrom(ctx context.Context) string {
	if name, ok := ctx.Value(clientContextKey{}).(string); ok {
		return name
	}
	return legacyClient
}

// statusRecorder remembers the status a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}
