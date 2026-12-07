package main

import (
	"context"
	"log/slog"
	"net/http"
	"time"
	"unicode/utf8"
)

// sendRecord collects what one /send or /edit request did, for its single log line.
// It never holds message text.
type sendRecord struct {
	endpoint      string // "send" or "edit"; the log line's msg
	correlationID string
	chatID        int64
	threadID      int
	parseMode     string
	textLength    int
	messageID     int
	err           string
}

type sendRecordKey struct{}

// sendRecordFrom returns the request's record, or a throwaway one when the
// handler runs without the auth middleware.
func sendRecordFrom(ctx context.Context) *sendRecord {
	if rec, ok := ctx.Value(sendRecordKey{}).(*sendRecord); ok {
		return rec
	}
	return &sendRecord{}
}

func (rec *sendRecord) setRequest(req SendRequest) {
	rec.chatID = req.ChatID
	rec.threadID = req.MessageThreadID
	rec.parseMode = req.ParseMode
	rec.textLength = utf8.RuneCountInString(req.Text)
}

// logSend writes the request's one delivery line. Telegram and transport
// failures log at ERROR, throttling and cancellation at WARN, the rest at INFO.
func logSend(ctx context.Context, rec *sendRecord, client string, status int, started time.Time) {
	level := slog.LevelInfo
	switch {
	case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		level = slog.LevelWarn
	case status >= 500:
		level = slog.LevelError
	}

	attrs := []slog.Attr{
		slog.String("client", client),
		slog.Int("status", status),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()),
	}
	if rec.correlationID != "" {
		attrs = append(attrs, slog.String("correlation_id", rec.correlationID))
	}
	if rec.chatID != 0 {
		attrs = append(attrs, slog.Int64("chat_id", rec.chatID), slog.Int("text_length", rec.textLength))
	}
	if rec.threadID != 0 {
		attrs = append(attrs, slog.Int("message_thread_id", rec.threadID))
	}
	if rec.parseMode != "" {
		attrs = append(attrs, slog.String("parse_mode", rec.parseMode))
	}
	if rec.messageID != 0 {
		attrs = append(attrs, slog.Int("message_id", rec.messageID))
	}
	if rec.err != "" {
		attrs = append(attrs, slog.String("error", redactBotToken(rec.err)))
	}
	msg := rec.endpoint
	if msg == "" {
		msg = "send"
	}
	slog.LogAttrs(ctx, level, msg, attrs...)
}
