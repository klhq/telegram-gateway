package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Destination is one chat, and optionally one forum topic in it, that the
// gateway may send to. A zero MessageThreadID means messages without a topic.
type Destination struct {
	ChatID          int64 `json:"chat_id"`
	MessageThreadID int   `json:"message_thread_id,omitempty"`
}

func (d Destination) String() string {
	if d.MessageThreadID == 0 {
		return fmt.Sprintf("chat_id=%d", d.ChatID)
	}
	return fmt.Sprintf("chat_id=%d message_thread_id=%d", d.ChatID, d.MessageThreadID)
}

// applyDestinationSources reads TELEGRAM_THREAD_ID, DESTINATIONS_JSON and
// ALLOWED_USER_IDS, each replacing its config file value when set.
func applyDestinationSources(cfg *Config) error {
	if thread := os.Getenv("TELEGRAM_THREAD_ID"); thread != "" {
		parsed, err := strconv.Atoi(thread)
		if err != nil {
			return fmt.Errorf("TELEGRAM_THREAD_ID must be an integer: %w", err)
		}
		cfg.TelegramThreadID = parsed
	}
	if data := os.Getenv("DESTINATIONS_JSON"); data != "" {
		var destinations []Destination
		if err := json.Unmarshal([]byte(data), &destinations); err != nil {
			return fmt.Errorf("failed to parse DESTINATIONS_JSON: %w", err)
		}
		if destinations == nil {
			return fmt.Errorf("DESTINATIONS_JSON must be a JSON array")
		}
		cfg.Destinations = destinations
	}
	if users := os.Getenv("ALLOWED_USER_IDS"); users != "" {
		var ids []int64
		for _, field := range strings.Split(users, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(field), 10, 64)
			if err != nil {
				return fmt.Errorf("ALLOWED_USER_IDS must be comma-separated integers: %w", err)
			}
			ids = append(ids, id)
		}
		cfg.AllowedUserIDs = ids
	}
	return nil
}

// validateDestinations checks the default topic and the allowlist.
func (cfg *Config) validateDestinations() error {
	if cfg.TelegramThreadID < 0 {
		return fmt.Errorf("telegram_thread_id must be positive")
	}
	if cfg.TelegramThreadID != 0 && cfg.TelegramChatID == 0 {
		return fmt.Errorf("telegram_thread_id requires telegram_chat_id")
	}
	seen := map[Destination]bool{}
	for i, d := range cfg.Destinations {
		if d.ChatID == 0 {
			return fmt.Errorf("destinations[%d]: chat_id is required", i)
		}
		if d.MessageThreadID < 0 {
			return fmt.Errorf("destinations[%d]: message_thread_id must be positive", i)
		}
		if seen[d] {
			return fmt.Errorf("destinations[%d]: %s is listed twice", i, d)
		}
		seen[d] = true
	}
	for i, id := range cfg.AllowedUserIDs {
		if id <= 0 {
			return fmt.Errorf("allowed_user_ids[%d] must be a positive user ID", i)
		}
	}
	return nil
}

// defaultDestination is where /send goes when the request names no chat.
func (cfg *Config) defaultDestination() Destination {
	return Destination{ChatID: cfg.TelegramChatID, MessageThreadID: cfg.TelegramThreadID}
}

// allowsDestination reports whether /send may post to d. With no allowlist
// every destination is allowed. The default destination always is.
func (cfg *Config) allowsDestination(d Destination) bool {
	if len(cfg.Destinations) == 0 {
		return true
	}
	if cfg.TelegramChatID != 0 && d == cfg.defaultDestination() {
		return true
	}
	for _, allowed := range cfg.Destinations {
		if allowed == d {
			return true
		}
	}
	return false
}

// allowsEditChat reports whether /edit may change a message in chatID. An
// edit names no topic, so any allowed destination in the chat admits it.
func (cfg *Config) allowsEditChat(chatID int64) bool {
	return len(cfg.Destinations) == 0 || cfg.knownChat(chatID)
}

// acceptsUpdateChat reports whether a callback or message from chatID is
// handled. With neither a default chat nor an allowlist, every chat is.
func (cfg *Config) acceptsUpdateChat(chatID int64) bool {
	if cfg.TelegramChatID == 0 && len(cfg.Destinations) == 0 {
		return true
	}
	return cfg.knownChat(chatID)
}

func (cfg *Config) knownChat(chatID int64) bool {
	if cfg.TelegramChatID != 0 && chatID == cfg.TelegramChatID {
		return true
	}
	for _, d := range cfg.Destinations {
		if d.ChatID == chatID {
			return true
		}
	}
	return false
}

// allowsUser reports whether userID may press buttons and send routed
// messages. With no allowlist every user may.
func (cfg *Config) allowsUser(userID int64) bool {
	if len(cfg.AllowedUserIDs) == 0 {
		return true
	}
	for _, id := range cfg.AllowedUserIDs {
		if id == userID {
			return true
		}
	}
	return false
}
