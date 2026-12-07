package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/time/rate"
)

// DefaultHTTPTransport returns a tuned http.Transport for internal receiver services.
func DefaultHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   25,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// TelegramHTTPTransport returns a tuned http.Transport for Telegram Bot API communication.
func TelegramHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        50,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     120 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

const (
	HeaderCorrelationID       = "X-Correlation-ID"
	HeaderRequestID           = "X-Request-ID"
	HeaderGatewaySignature    = "X-Gateway-Signature"
	HeaderTelegramSecretToken = "X-Telegram-Bot-Api-Secret-Token"
)

// Gateway holds the state for the HTTP server and Telegram bot client
type Gateway struct {
	Bot    *tgbotapi.BotAPI
	Config *Config
	Client *http.Client
	WG     sync.WaitGroup

	// APIEndpoint is the Bot API URL template, as in tgbotapi.APIEndpoint.
	APIEndpoint string

	// Health / Readiness
	lastPollSuccess atomic.Int64

	// Rate Limiting
	limiterOnce   sync.Once
	globalLimiter *rate.Limiter
	chatLimiters  map[int64]*rate.Limiter
	chatMu        sync.RWMutex
}

// initRateLimiters initializes the global and per-chat rate limiters in a thread-safe lazy manner
func (gw *Gateway) initRateLimiters() {
	gw.limiterOnce.Do(func() {
		globalLimit := 30.0
		if gw.Config != nil {
			if gw.Config.RateLimits.GlobalPerSecond > 0 {
				globalLimit = gw.Config.RateLimits.GlobalPerSecond
			}
		}
		gw.globalLimiter = rate.NewLimiter(rate.Limit(globalLimit), int(globalLimit))
		gw.chatLimiters = make(map[int64]*rate.Limiter)
	})
}

func (gw *Gateway) getChatLimiter(chatID int64) *rate.Limiter {
	gw.initRateLimiters()
	gw.chatMu.RLock()
	lim, exists := gw.chatLimiters[chatID]
	gw.chatMu.RUnlock()
	if exists {
		return lim
	}

	gw.chatMu.Lock()
	defer gw.chatMu.Unlock()
	// Double check
	if lim, exists = gw.chatLimiters[chatID]; exists {
		return lim
	}

	chatLimit := 1.0
	if gw.Config != nil && gw.Config.RateLimits.ChatPerSecond > 0 {
		chatLimit = gw.Config.RateLimits.ChatPerSecond
	}
	lim = rate.NewLimiter(rate.Limit(chatLimit), 3)
	gw.chatLimiters[chatID] = lim
	return lim
}

// SendRequest represents the payload for POST /send
type SendRequest struct {
	ChatID                int64                          `json:"chat_id"`
	MessageThreadID       int                            `json:"message_thread_id,omitempty"`
	Text                  string                         `json:"text"`
	ReplyMarkup           *tgbotapi.InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	ParseMode             string                         `json:"parse_mode,omitempty"`
	DisableWebPagePreview bool                           `json:"disable_web_page_preview,omitempty"`
	DisableNotification   bool                           `json:"disable_notification,omitempty"`
}

// SendResponse represents the response back to the client on successful send
type SendResponse struct {
	MessageID int   `json:"message_id"`
	ChatID    int64 `json:"chat_id"`
}

// ErrorResponse represents the error response body
type ErrorResponse struct {
	Error string `json:"error"`
}

// CallbackPayload represents the simplified JSON payload forwarded to the downstream receiver service
type CallbackPayload struct {
	CallbackQueryID string `json:"callback_query_id"`
	FromID          int64  `json:"from_id"`
	Username        string `json:"username"`
	ChatID          int64  `json:"chat_id"`
	MessageID       int    `json:"message_id"`
	Data            string `json:"data"`
}

// ReceiverResponse represents the optional JSON response from the receiver service
type ReceiverResponse struct {
	Text      string `json:"text,omitempty"`
	ShowAlert bool   `json:"show_alert,omitempty"`
}

// requireAuth resolves the caller's key to a client, attaches the client and
// a delivery record to the request context, and when the request ends records
// its final status per client and writes its one delivery log line.
func (gw *Gateway) requireAuth(endpoint string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		sw := &statusRecorder{ResponseWriter: w}
		record := &sendRecord{endpoint: endpoint}
		client, ok := authenticate(gw.Config, r.Header.Get("Authorization"))
		if !ok {
			client = unauthenticatedClient
		}
		defer func() {
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			metricSendRequests.WithLabelValues(strconv.Itoa(status), client, endpoint).Inc()
			logSend(r.Context(), record, client, status, started)
		}()
		if !ok {
			record.err = "Unauthorized"
			gw.writeError(sw, http.StatusUnauthorized, "Unauthorized")
			return
		}
		ctx := context.WithValue(r.Context(), clientContextKey{}, client)
		ctx = context.WithValue(ctx, sendRecordKey{}, record)
		next(sw, r.WithContext(ctx))
	}
}

// requestCorrelationID takes the caller's correlation or request ID, or
// makes one, and echoes it in the response.
func requestCorrelationID(w http.ResponseWriter, r *http.Request, prefix string) string {
	id := r.Header.Get(HeaderCorrelationID)
	if id == "" {
		id = r.Header.Get(HeaderRequestID)
	}
	if id == "" {
		id = generateCorrelationID(prefix)
	}
	w.Header().Set(HeaderCorrelationID, id)
	return id
}

func validParseMode(mode string) bool {
	switch mode {
	case "", "Markdown", "MarkdownV2", "HTML":
		return true
	}
	return false
}

// HandleSend handles POST /send requests and routes them to the Telegram Bot API
func (gw *Gateway) HandleSend(w http.ResponseWriter, r *http.Request) {
	record := sendRecordFrom(r.Context())
	if r.Method != http.MethodPost {
		gw.failSend(w, record, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	record.correlationID = requestCorrelationID(w, r, "send")

	var req SendRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		gw.failSend(w, record, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	if req.ChatID == 0 {
		if gw.Config.TelegramChatID == 0 {
			gw.failSend(w, record, http.StatusBadRequest, "chat_id is required")
			return
		}
		req.ChatID = gw.Config.TelegramChatID
		if req.MessageThreadID == 0 {
			req.MessageThreadID = gw.Config.TelegramThreadID
		}
	}
	record.setRequest(req)
	if req.Text == "" {
		gw.failSend(w, record, http.StatusBadRequest, "text is required")
		return
	}
	if !validParseMode(req.ParseMode) {
		gw.failSend(w, record, http.StatusBadRequest, "unsupported parse_mode")
		return
	}
	if req.MessageThreadID < 0 {
		gw.failSend(w, record, http.StatusBadRequest, "message_thread_id must be positive")
		return
	}
	if dest := (Destination{ChatID: req.ChatID, MessageThreadID: req.MessageThreadID}); !gw.Config.allowsDestination(dest) {
		gw.failSend(w, record, http.StatusForbidden, "destination "+dest.String()+" is not allowed for this gateway")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), sendDeadline)
	defer cancel()

	if wait, err := gw.acquireSendSlot(ctx, req.ChatID); err != nil {
		if errors.Is(err, errRateLimited) {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
			gw.failSend(w, record, http.StatusTooManyRequests, "Rate limit exceeded")
			return
		}
		gw.failSend(w, record, http.StatusServiceUnavailable, "Request canceled before sending")
		return
	}

	sentMsg, err := gw.sendMessage(ctx, req)
	if err != nil {
		status, message, retryAfter := sendFailure(err)
		if retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		}
		gw.failSend(w, record, status, message)
		return
	}

	record.messageID = sentMsg.MessageID
	resp := SendResponse{
		MessageID: sentMsg.MessageID,
		ChatID:    sentMsg.Chat.ID,
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// StartUpdateLoop starts the long-polling loop to get updates from Telegram
func (gw *Gateway) StartUpdateLoop(ctx context.Context) {
	offset := 0

	slog.Info("Starting Telegram updates polling loop...")
	backoffAttempt := 0
	for {
		select {
		case <-ctx.Done():
			slog.Info("Stopping Telegram updates polling loop...")
			return
		default:
			updates, err := gw.fetchUpdates(offset)
			if err != nil {
				// If the loop was canceled during updates fetch, exit cleanly
				select {
				case <-ctx.Done():
					return
				default:
				}
				// Honor Telegram's "Too Many Requests: retry after N" directive.
				// If present, use that as the floor; otherwise exponential backoff
				// capped at 30s with ±25% jitter.
				var sleep time.Duration
				if retryAfter := parseTelegramRetryAfter(err); retryAfter > 0 {
					// Add a small buffer on top of Telegram's required wait
					sleep = retryAfter + time.Second
					// Don't increment backoffAttempt — this wasn't a transient failure
				} else {
					// Exponential backoff: 1s, 2s, 4s … capped at 30s, with ±25% jitter
					capSec := 30
					backoffSec := 1 << backoffAttempt
					if backoffSec > capSec {
						backoffSec = capSec
					}
					backoffBase := time.Duration(backoffSec) * time.Second
					jitter := time.Duration(rand.Int63n(int64(backoffBase) / 4)) //nolint:gosec
					sleep = backoffBase + jitter
					backoffAttempt++
				}
				slog.Error("Error getting updates from Telegram", "error", err, "retry_in", sleep)
				select {
				case <-time.After(sleep):
				case <-ctx.Done():
					return
				}
				continue
			}
			// Successful poll — reset backoff and update health timestamp
			backoffAttempt = 0
			gw.lastPollSuccess.Store(time.Now().Unix())

			for _, update := range updates {
				// Dispatch each update in its own goroutine so a slow or hanging
				// downstream backend cannot stall the polling loop.
				gw.WG.Add(1)
				go func(raw []byte) {
					defer gw.WG.Done()
					gw.HandleRawUpdate(raw)
				}(update.Raw)

				if update.ID >= offset {
					offset = update.ID + 1
				}
			}
		}
	}
}

// HandleUpdate processes a single incoming update from Telegram
func (gw *Gateway) HandleUpdate(update tgbotapi.Update) {
	if update.CallbackQuery == nil {
		slog.Debug("Received non-callback update", "update_id", update.UpdateID)
		return
	}

	cb := update.CallbackQuery
	correlationID := generateCorrelationID("cb")

	// Accept callbacks only from the default chat and the allowed destinations,
	// and only from allowed users, since any member of a group can press a button.
	if !gw.Config.acceptsUpdateChat(callbackChatID(cb)) {
		slog.Warn("Rejected callback query from a chat this gateway does not serve",
			"received", callbackChatID(cb), "callback_id", cb.ID, "correlation_id", correlationID)
		gw.answerCallback(cb.ID, "Unauthorized chat source", true)
		metricCallbackForward.WithLabelValues("unauthorized", "unauthorized_chat").Inc()
		return
	}
	if len(gw.Config.AllowedUserIDs) > 0 && (cb.From == nil || !gw.Config.allowsUser(cb.From.ID)) {
		slog.Warn("Rejected callback query from a user not in allowed_user_ids",
			"callback_id", cb.ID, "correlation_id", correlationID)
		gw.answerCallback(cb.ID, "You are not allowed to use this button", true)
		metricCallbackForward.WithLabelValues("unauthorized", "unauthorized_user").Inc()
		return
	}

	data := cb.Data

	matchedPrefix, targetURL, ok := matchRoute(gw.Config.Routes, data)
	if !ok {
		slog.Warn("Received callback query with unknown prefix", "data", data, "callback_id", cb.ID, "correlation_id", correlationID)
		gw.answerCallback(cb.ID, "Unknown callback query prefix", true)
		metricCallbackForward.WithLabelValues("unknown", "unknown_prefix").Inc()
		return
	}

	// Prepare simplified payload
	payload := CallbackPayload{
		CallbackQueryID: cb.ID,
		FromID:          cb.From.ID,
		Username:        cb.From.UserName,
		Data:            cb.Data,
	}
	if cb.Message != nil {
		payload.ChatID = cb.Message.Chat.ID
		payload.MessageID = cb.Message.MessageID
	}

	// Forward payload to the receiver backend via POST with 5s timeout
	err := gw.forwardCallbackToReceiver(matchedPrefix, targetURL, payload, correlationID)
	if err != nil {
		slog.Error("Error forwarding callback to receiver", "prefix", matchedPrefix, "target_url", targetURL, "correlation_id", correlationID, "error", err)
		gw.answerCallback(cb.ID, "Receiver backend unreachable", true)
	}
}

func callbackChatID(cb *tgbotapi.CallbackQuery) int64 {
	if cb.Message == nil || cb.Message.Chat == nil {
		return 0
	}
	return cb.Message.Chat.ID
}

// matchRoute returns the route whose prefix matches data. A prefix matches when
// data starts with it followed by ":". The longest match wins, so "a:b" takes
// precedence over "a". Prefixes that normalize to the same match ("a" and "a:")
// are resolved by key order, which keeps the result independent of map iteration.
func matchRoute(routes map[string]string, data string) (prefix, url string, ok bool) {
	bestLen := -1
	for p, u := range routes {
		matchPrefix := p
		if !strings.HasSuffix(matchPrefix, ":") {
			matchPrefix += ":"
		}
		if !strings.HasPrefix(data, matchPrefix) {
			continue
		}
		if n := len(matchPrefix); n > bestLen || (n == bestLen && p < prefix) {
			prefix, url, bestLen = p, u, n
		}
	}
	return prefix, url, bestLen >= 0
}

// forwardCallbackToReceiver POSTs payload to receiver with transient retries and answers the Telegram callback query accordingly
func (gw *Gateway) forwardCallbackToReceiver(prefix string, targetURL string, payload CallbackPayload, correlationID string) error {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		metricCallbackForward.WithLabelValues(prefix, "marshal_error").Inc()
		return fmt.Errorf("failed to marshal callback payload: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	startTime := time.Now()
	defer func() {
		metricCallbackLatency.WithLabelValues(prefix).Observe(time.Since(startTime).Seconds())
	}()

	resp, outcome, err := gw.postWithRetry(ctx, targetURL, bodyBytes, correlationID)
	if err != nil {
		metricCallbackForward.WithLabelValues(prefix, outcome).Inc()
		return err
	}
	defer resp.Body.Close()

	// Read optional response JSON
	var rxResp ReceiverResponse
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&rxResp); err != nil {
		// Response is empty or not JSON, which is acceptable. Acknowledge with empty string.
		gw.answerCallback(payload.CallbackQueryID, "", false)
		metricCallbackForward.WithLabelValues(prefix, "success_empty").Inc()
		return nil
	}

	gw.answerCallback(payload.CallbackQueryID, rxResp.Text, rxResp.ShowAlert)
	metricCallbackForward.WithLabelValues(prefix, "success_response").Inc()
	return nil
}

// postWithRetry POSTs body to targetURL, signed when webhook_secret is set.
// Transport errors and 5xx responses are retried up to three attempts; other
// non-200 responses fail at once. On success the caller must close the
// response body. On failure outcome is a short label for metrics.
func (gw *Gateway) postWithRetry(ctx context.Context, targetURL string, body []byte, correlationID string) (resp *http.Response, outcome string, err error) {
	var signature string
	if gw.Config.WebhookSecret != "" {
		mac := hmac.New(sha256.New, []byte(gw.Config.WebhookSecret))
		mac.Write(body)
		signature = hex.EncodeToString(mac.Sum(nil))
	}

	const maxAttempts = 3
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
		if err != nil {
			return nil, "request_create_error", fmt.Errorf("failed to create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderCorrelationID, correlationID)
		req.Header.Set(HeaderRequestID, correlationID)
		if signature != "" {
			req.Header.Set(HeaderGatewaySignature, signature)
		}

		var retryErr error
		resp, err := gw.Client.Do(req)
		switch {
		case err != nil:
			retryErr, outcome = fmt.Errorf("request failed: %w", err), "transport_error"
		case resp.StatusCode >= 500 && resp.StatusCode <= 599:
			_ = resp.Body.Close()
			retryErr, outcome = fmt.Errorf("receiver returned status code %d", resp.StatusCode), "status_"+strconv.Itoa(resp.StatusCode)
		case resp.StatusCode != http.StatusOK:
			_ = resp.Body.Close()
			return nil, "status_" + strconv.Itoa(resp.StatusCode), fmt.Errorf("receiver returned status code %d", resp.StatusCode)
		default:
			return resp, "", nil
		}

		if attempt == maxAttempts {
			return nil, outcome, retryErr
		}
		slog.Warn("Transient error forwarding to receiver, retrying...", "target_url", targetURL, "attempt", attempt, "error", retryErr, "correlation_id", correlationID)
		select {
		case <-time.After(time.Duration(attempt*100) * time.Millisecond):
		case <-ctx.Done():
			return nil, "timeout", fmt.Errorf("request timeout during retry: %w", ctx.Err())
		}
	}
}

// answerCallback calls Telegram's answerCallbackQuery method to acknowledge the callback
func (gw *Gateway) answerCallback(callbackQueryID string, text string, showAlert bool) {
	if gw.Bot == nil {
		return
	}
	callbackConfig := tgbotapi.NewCallback(callbackQueryID, text)
	callbackConfig.ShowAlert = showAlert

	_, err := gw.Bot.Request(callbackConfig)
	if err != nil {
		slog.Error("Error answering callback query", "callback_query_id", callbackQueryID, "error", err)
	}
}

// failSend records message as the request's error and writes it.
func (gw *Gateway) failSend(w http.ResponseWriter, record *sendRecord, statusCode int, message string) {
	record.err = message
	gw.writeError(w, statusCode, message)
}

func (gw *Gateway) writeError(w http.ResponseWriter, statusCode int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(ErrorResponse{Error: message})
}

// HandleHealth handles GET /health requests (Liveness check)
func (gw *Gateway) HandleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		gw.writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

// HandleReady handles GET /ready requests and returns 200 OK if polling is healthy (poll within 2 minutes),
// or 503 Service Unavailable if polling has stalled.
func (gw *Gateway) HandleReady(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		gw.writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	w.Header().Set("Content-Type", "application/json")

	lastPoll := gw.lastPollSuccess.Load()
	if lastPoll == 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "not_ready",
			"reason": "polling loop not active or first poll pending",
		})
		return
	}

	stalledThreshold := 2 * time.Minute
	timeSinceLastPoll := time.Since(time.Unix(lastPoll, 0))

	if timeSinceLastPoll > stalledThreshold {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":             "not_ready",
			"reason":             "polling_stalled",
			"seconds_since_poll": int(timeSinceLastPoll.Seconds()),
		})
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":             "ok",
		"seconds_since_poll": int(timeSinceLastPoll.Seconds()),
	})
}

// HandleWebhook handles incoming POST update payloads sent by Telegram Webhook.
func (gw *Gateway) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		gw.writeError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	// Validate secret token if TELEGRAM_WEBHOOK_SECRET is set
	if gw.Config.TelegramWebhookSecret != "" {
		secretHeader := r.Header.Get(HeaderTelegramSecretToken)
		if secretHeader != gw.Config.TelegramWebhookSecret {
			slog.Warn("Unauthorized webhook request: secret token mismatch")
			gw.writeError(w, http.StatusUnauthorized, "Unauthorized webhook request")
			return
		}
	}

	body, err := io.ReadAll(r.Body)
	if err != nil || !json.Valid(body) {
		slog.Error("Failed to read webhook JSON update", "error", err)
		gw.writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	// Record successful health timestamp
	gw.lastPollSuccess.Store(time.Now().Unix())

	// Dispatch update handling asynchronously
	gw.WG.Add(1)
	go func() {
		defer gw.WG.Done()
		gw.HandleRawUpdate(body)
	}()

	w.WriteHeader(http.StatusOK)
}

// Routes returns the configured HTTP handler for all gateway endpoints
func (gw *Gateway) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/send", gw.requireAuth("send", gw.HandleSend))
	mux.HandleFunc("/edit", gw.requireAuth("edit", gw.HandleEdit))
	mux.HandleFunc("/health", gw.HandleHealth)
	mux.HandleFunc("/ready", gw.HandleReady)
	mux.Handle("/metrics", promhttp.Handler())

	if gw.Config != nil && strings.ToLower(gw.Config.Mode) == "webhook" {
		webhookPath := gw.Config.WebhookPath
		if webhookPath == "" {
			webhookPath = "/webhook"
		}
		mux.HandleFunc(webhookPath, gw.HandleWebhook)
	}

	return mux
}

// parseTelegramRetryAfter extracts the wait duration from a Telegram
// "Too Many Requests: retry after N" error. Returns 0 if not applicable.
func parseTelegramRetryAfter(err error) time.Duration {
	if err == nil {
		return 0
	}
	msg := err.Error()
	// Telegram sends "Too Many Requests: retry after N" where N is seconds
	const prefix = "Too Many Requests: retry after "
	idx := strings.Index(msg, prefix)
	if idx == -1 {
		return 0
	}
	numStr := strings.TrimSpace(msg[idx+len(prefix):])
	// numStr may have trailing content; take only the leading integer
	if i := strings.IndexFunc(numStr, func(r rune) bool {
		return r < '0' || r > '9'
	}); i != -1 {
		numStr = numStr[:i]
	}
	n, parseErr := strconv.Atoi(numStr)
	if parseErr != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// RegisterWebhook registers the configured webhook URL and secret token with the Telegram Bot API.
func (gw *Gateway) RegisterWebhook() error {
	if gw.Config == nil || strings.ToLower(gw.Config.Mode) != "webhook" {
		return nil
	}
	fullWebhookURL := strings.TrimRight(gw.Config.WebhookURL, "/") + gw.Config.WebhookPath
	slog.Info("Configuring Telegram Webhook...", "url", fullWebhookURL)

	params := tgbotapi.Params{
		"url":             fullWebhookURL,
		"allowed_updates": allowedUpdates,
	}
	if gw.Config.TelegramWebhookSecret != "" {
		params["secret_token"] = gw.Config.TelegramWebhookSecret
	}
	if _, err := gw.Bot.MakeRequest("setWebhook", params); err != nil {
		return fmt.Errorf("failed to register Telegram Webhook: %w", err)
	}
	slog.Info("Telegram Webhook registered successfully", "path", gw.Config.WebhookPath)
	return nil
}

// generateCorrelationID creates a unique correlation identifier for end-to-end tracing.
func generateCorrelationID(prefix string) string {
	b := make([]byte, 8)
	_, _ = crand.Read(b)
	return fmt.Sprintf("%s-%x", prefix, b)
}
