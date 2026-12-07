package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// telegramError is a response Telegram sent with "ok": false.
type telegramError struct {
	Code        int
	Description string
	RetryAfter  int // seconds, from parameters.retry_after
}

func (e *telegramError) Error() string {
	return fmt.Sprintf("telegram error %d: %s", e.Code, e.Description)
}

// redactedError hides the bot token in an error's text while keeping the
// chain, so callers can still test for context.DeadlineExceeded.
type redactedError struct{ err error }

func (e redactedError) Error() string { return redactBotToken(e.err.Error()) }
func (e redactedError) Unwrap() error { return e.err }

// callTelegram calls a Bot API method under ctx and decodes the result into
// result. A response with "ok": false comes back as *telegramError.
func (gw *Gateway) callTelegram(ctx context.Context, method string, params url.Values, result any) error {
	endpoint := fmt.Sprintf(gw.APIEndpoint, gw.Bot.Token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(params.Encode()))
	if err != nil {
		return redactedError{err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := gw.Bot.Client.Do(req)
	if err != nil {
		return redactedError{err}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return redactedError{err}
	}
	var apiResp struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return fmt.Errorf("telegram returned HTTP %d with a body that is not JSON", resp.StatusCode)
	}
	if !apiResp.OK {
		return &telegramError{
			Code:        apiResp.ErrorCode,
			Description: apiResp.Description,
			RetryAfter:  apiResp.Parameters.RetryAfter,
		}
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(apiResp.Result, result)
}

// sentMessage is the part of Telegram's Message that /send returns.
type sentMessage struct {
	MessageID int `json:"message_id"`
	Chat      struct {
		ID int64 `json:"id"`
	} `json:"chat"`
}

// sendMessage sends req through the Bot API under ctx.
func (gw *Gateway) sendMessage(ctx context.Context, req SendRequest) (sentMessage, error) {
	params := url.Values{}
	params.Set("chat_id", strconv.FormatInt(req.ChatID, 10))
	params.Set("text", req.Text)
	if req.MessageThreadID != 0 {
		params.Set("message_thread_id", strconv.Itoa(req.MessageThreadID))
	}
	if req.ParseMode != "" {
		params.Set("parse_mode", req.ParseMode)
	}
	if req.DisableWebPagePreview {
		params.Set("disable_web_page_preview", "true")
	}
	if req.DisableNotification {
		params.Set("disable_notification", "true")
	}
	if req.ReplyMarkup != nil {
		markup, err := json.Marshal(req.ReplyMarkup)
		if err != nil {
			return sentMessage{}, err
		}
		params.Set("reply_markup", string(markup))
	}

	var sent sentMessage
	err := gw.callTelegram(ctx, "sendMessage", params, &sent)
	return sent, err
}

// sendFailure maps an error from sendMessage to the status and message /send
// returns, and the Retry-After seconds when the caller should wait.
func sendFailure(err error) (status int, message string, retryAfter int) {
	var tgErr *telegramError
	switch {
	case errors.As(err, &tgErr):
		message = redactBotToken(tgErr.Description)
		switch tgErr.Code {
		case http.StatusBadRequest, http.StatusForbidden:
			return tgErr.Code, message, 0
		case http.StatusTooManyRequests:
			retryAfter = tgErr.RetryAfter
			if retryAfter <= 0 {
				retryAfter = int(parseTelegramRetryAfter(errors.New(tgErr.Description)).Seconds())
			}
			return http.StatusTooManyRequests, message, max(retryAfter, 1)
		default:
			return http.StatusBadGateway, message, 0
		}
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "Telegram did not answer in time; the message may have been delivered", 0
	default:
		return http.StatusBadGateway, "Telegram request failed: " + redactBotToken(err.Error()), 0
	}
}
