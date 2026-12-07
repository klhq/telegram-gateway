package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// EditRequest is the payload for POST /edit.
type EditRequest struct {
	ChatID                int64                          `json:"chat_id"`
	MessageID             int                            `json:"message_id"`
	Text                  string                         `json:"text"`
	ReplyMarkup           *tgbotapi.InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	ParseMode             string                         `json:"parse_mode,omitempty"`
	DisableWebPagePreview bool                           `json:"disable_web_page_preview,omitempty"`
}

// EditResponse is the body of a successful /edit.
type EditResponse struct {
	OK        bool `json:"ok"`
	MessageID int  `json:"message_id"`
}

// HandleEdit handles POST /edit: it changes the text of a message the bot sent.
func (gw *Gateway) HandleEdit(w http.ResponseWriter, r *http.Request) {
	record := sendRecordFrom(r.Context())
	if r.Method != http.MethodPost {
		gw.failSend(w, record, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	record.correlationID = requestCorrelationID(w, r, "edit")

	var req EditRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		gw.failSend(w, record, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if req.ChatID == 0 {
		gw.failSend(w, record, http.StatusBadRequest, "chat_id is required")
		return
	}
	record.chatID = req.ChatID
	record.parseMode = req.ParseMode
	record.textLength = utf8.RuneCountInString(req.Text)
	if req.MessageID <= 0 {
		gw.failSend(w, record, http.StatusBadRequest, "message_id is required")
		return
	}
	if req.Text == "" {
		gw.failSend(w, record, http.StatusBadRequest, "text is required")
		return
	}
	if !validParseMode(req.ParseMode) {
		gw.failSend(w, record, http.StatusBadRequest, "unsupported parse_mode")
		return
	}
	if !gw.Config.allowsEditChat(req.ChatID) {
		gw.failSend(w, record, http.StatusForbidden, "chat_id="+strconv.FormatInt(req.ChatID, 10)+" is not allowed for this gateway")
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

	if err := gw.editMessageText(ctx, req); err != nil && !isNotModified(err) {
		status, message, retryAfter := sendFailure(err)
		if retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		}
		gw.failSend(w, record, status, message)
		return
	}

	record.messageID = req.MessageID
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(EditResponse{OK: true, MessageID: req.MessageID})
}

// editMessageText edits req's message through the Bot API under ctx.
func (gw *Gateway) editMessageText(ctx context.Context, req EditRequest) error {
	params := url.Values{}
	params.Set("chat_id", strconv.FormatInt(req.ChatID, 10))
	params.Set("message_id", strconv.Itoa(req.MessageID))
	params.Set("text", req.Text)
	if req.ParseMode != "" {
		params.Set("parse_mode", req.ParseMode)
	}
	if req.DisableWebPagePreview {
		params.Set("disable_web_page_preview", "true")
	}
	if req.ReplyMarkup != nil {
		markup, err := json.Marshal(req.ReplyMarkup)
		if err != nil {
			return err
		}
		params.Set("reply_markup", string(markup))
	}
	return gw.callTelegram(ctx, "editMessageText", params, nil)
}

// isNotModified reports Telegram's refusal to edit a message into the text
// it already shows, which leaves the message as the caller asked.
func isNotModified(err error) bool {
	var tgErr *telegramError
	return errors.As(err, &tgErr) && tgErr.Code == http.StatusBadRequest &&
		strings.Contains(tgErr.Description, "message is not modified")
}
