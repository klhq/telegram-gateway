package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// allowedUpdates is the update types the gateway asks Telegram to deliver.
const allowedUpdates = `["message","callback_query"]`

// commandNamePattern matches the command names Telegram accepts.
var commandNamePattern = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// MessageRoutes maps inbound messages to receiver URLs.
type MessageRoutes struct {
	Commands map[string]string `json:"commands,omitempty"`
	Default  string            `json:"default,omitempty"`
}

func (mr MessageRoutes) validate() error {
	for name, url := range mr.Commands {
		if !commandNamePattern.MatchString(name) {
			return fmt.Errorf("message_routes.commands: %q is not a valid command name (1-32 of [a-z0-9_])", name)
		}
		if url == "" {
			return fmt.Errorf("message_routes.commands.%s: receiver URL is required", name)
		}
	}
	return nil
}

// rawUpdate is one update from Telegram, kept as the bytes Telegram sent.
type rawUpdate struct {
	ID  int
	Raw json.RawMessage
}

// fetchUpdates calls getUpdates and returns each update as raw JSON, so fields
// the bot library does not model still reach receivers.
func (gw *Gateway) fetchUpdates(offset int) ([]rawUpdate, error) {
	params := tgbotapi.Params{
		"timeout":         "30",
		"allowed_updates": allowedUpdates,
	}
	params.AddNonZero("offset", offset)

	resp, err := gw.Bot.MakeRequest("getUpdates", params)
	if err != nil {
		return nil, err
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(resp.Result, &raws); err != nil {
		return nil, fmt.Errorf("decode getUpdates result: %w", err)
	}
	updates := make([]rawUpdate, 0, len(raws))
	for _, raw := range raws {
		var head struct {
			UpdateID int `json:"update_id"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, fmt.Errorf("decode update: %w", err)
		}
		updates = append(updates, rawUpdate{ID: head.UpdateID, Raw: raw})
	}
	return updates, nil
}

// HandleRawUpdate dispatches one update in the form Telegram sent it.
// Messages are forwarded verbatim; everything else goes through HandleUpdate.
func (gw *Gateway) HandleRawUpdate(raw []byte) {
	var envelope struct {
		UpdateID int `json:"update_id"`
		Message  *struct {
			Text string `json:"text"`
			Chat struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		slog.Error("Failed to decode update", "error", err)
		return
	}
	if envelope.Message != nil {
		metricIncomingUpdates.WithLabelValues("message").Inc()
		gw.handleMessage(raw, envelope.Message.Chat.ID, envelope.Message.Text)
		return
	}

	var update tgbotapi.Update
	if err := json.Unmarshal(raw, &update); err != nil {
		slog.Error("Failed to decode update", "update_id", envelope.UpdateID, "error", err)
		return
	}
	if update.CallbackQuery != nil {
		metricIncomingUpdates.WithLabelValues("callback").Inc()
	} else {
		metricIncomingUpdates.WithLabelValues("other").Inc()
	}
	gw.HandleUpdate(update)
}

func (gw *Gateway) handleMessage(raw []byte, chatID int64, text string) {
	correlationID := generateCorrelationID("msg")

	if gw.Config.TelegramChatID != 0 && chatID != gw.Config.TelegramChatID {
		slog.Warn("Dropped message from a chat other than telegram_chat_id",
			"expected", gw.Config.TelegramChatID, "received", chatID, "correlation_id", correlationID)
		metricMessageForward.WithLabelValues("none", "unauthorized_chat").Inc()
		return
	}

	username := ""
	if gw.Bot != nil {
		username = gw.Bot.Self.UserName
	}
	route, targetURL, ok := routeMessage(gw.Config.MessageRoutes, text, username)
	if !ok {
		slog.Debug("Dropped message with no matching route", "correlation_id", correlationID)
		metricMessageForward.WithLabelValues(route, "unrouted").Inc()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, outcome, err := gw.postWithRetry(ctx, targetURL, raw, correlationID)
	if err != nil {
		slog.Error("Error forwarding message to receiver", "route", route, "target_url", targetURL, "correlation_id", correlationID, "error", err)
		metricMessageForward.WithLabelValues(route, outcome).Inc()
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	metricMessageForward.WithLabelValues(route, "success").Inc()
}

// routeMessage picks the receiver for a message. The route label is
// "command:<name>", "default", or "none" when nothing matches.
func routeMessage(routes MessageRoutes, text, botUsername string) (route, url string, ok bool) {
	if name, isCommand := matchCommand(text, botUsername); isCommand {
		if u, found := routes.Commands[name]; found {
			return "command:" + name, u, true
		}
	}
	if routes.Default != "" {
		return "default", routes.Default, true
	}
	return "none", "", false
}

// matchCommand returns the lower-cased command name when text starts with
// "/<name>" or "/<name>@<botUsername>". A command addressed to another bot
// does not match.
func matchCommand(text, botUsername string) (string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	token := text[1:]
	if i := strings.IndexAny(token, " \n"); i >= 0 {
		token = token[:i]
	}
	name, target, addressed := strings.Cut(token, "@")
	if addressed && !strings.EqualFold(target, botUsername) {
		return "", false
	}
	if name == "" {
		return "", false
	}
	return strings.ToLower(name), true
}
