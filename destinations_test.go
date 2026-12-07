package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	groupChat   = int64(-1004301358956)
	infraTopic  = 127
	tradeTopic  = 132
	privateChat = int64(1099445144)
)

// capturingTelegram records the form of every sendMessage or editMessageText call.
type capturingTelegram struct {
	mu    sync.Mutex
	forms []map[string]string
}

func (c *capturingTelegram) handler(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := map[string]string{"method": r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]}
	for k := range r.PostForm {
		form[k] = r.PostForm.Get(k)
	}
	c.mu.Lock()
	c.forms = append(c.forms, form)
	c.mu.Unlock()
	telegramOK(w, r)
}

func (c *capturingTelegram) last(t *testing.T) map[string]string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.forms) == 0 {
		t.Fatal("Telegram was not called")
	}
	return c.forms[len(c.forms)-1]
}

func groupConfig() *Config {
	return &Config{
		GatewayAPIKey:    "k",
		TelegramChatID:   groupChat,
		TelegramThreadID: infraTopic,
		Destinations:     []Destination{{ChatID: groupChat, MessageThreadID: tradeTopic}, {ChatID: privateChat}},
	}
}

func TestSendDefaultsToTheDefaultTopic(t *testing.T) {
	tg := &capturingTelegram{}
	gw, _ := newSendGateway(t, groupConfig(), tg.handler)

	if rr := routedSend(gw, "k", `{"text":"disk full"}`); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	form := tg.last(t)
	if form["chat_id"] != "-1004301358956" || form["message_thread_id"] != "127" {
		t.Errorf("sent to chat %s topic %s, want the default topic", form["chat_id"], form["message_thread_id"])
	}
}

func TestSendWithChatKeepsItsOwnTopic(t *testing.T) {
	tg := &capturingTelegram{}
	gw, _ := newSendGateway(t, groupConfig(), tg.handler)

	if rr := routedSend(gw, "k", `{"chat_id":1099445144,"text":"hi"}`); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	if _, ok := tg.last(t)["message_thread_id"]; ok {
		t.Error("a request naming its chat must not inherit the default topic")
	}
}

func TestSendDestinationAllowlist(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{"default topic named explicitly", `{"chat_id":-1004301358956,"message_thread_id":127,"text":"x"}`, http.StatusOK},
		{"listed topic", `{"chat_id":-1004301358956,"message_thread_id":132,"text":"x"}`, http.StatusOK},
		{"listed chat without topic", `{"chat_id":1099445144,"text":"x"}`, http.StatusOK},
		{"unlisted topic in a listed chat", `{"chat_id":-1004301358956,"message_thread_id":3,"text":"x"}`, http.StatusForbidden},
		{"group without topic", `{"chat_id":-1004301358956,"text":"x"}`, http.StatusForbidden},
		{"topic in a chat listed without one", `{"chat_id":1099445144,"message_thread_id":5,"text":"x"}`, http.StatusForbidden},
		{"unlisted chat", `{"chat_id":42,"text":"x"}`, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureSendLogs(t)
			gw, calls := newSendGateway(t, groupConfig(), telegramOK)
			rr := routedSend(gw, "k", tt.body)
			if rr.Code != tt.want {
				t.Fatalf("status %d, want %d: %s", rr.Code, tt.want, rr.Body)
			}
			if tt.want != http.StatusForbidden {
				return
			}
			if calls.Load() != 0 {
				t.Error("a refused destination reached Telegram")
			}
			if !strings.Contains(rr.Body.String(), "is not allowed") {
				t.Errorf("error body = %s", rr.Body)
			}
			line := onlySendLine(t, logs())
			if line["status"] != float64(403) || line["chat_id"] == nil {
				t.Errorf("log line = %v", line)
			}
		})
	}
}

func TestSendWithoutAllowlistAllowsAnyChat(t *testing.T) {
	gw, _ := newSendGateway(t, &Config{GatewayAPIKey: "k", TelegramChatID: privateChat}, telegramOK)
	if rr := routedSend(gw, "k", `{"chat_id":42,"message_thread_id":9,"text":"x"}`); rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
}

func TestLoadConfigDestinations(t *testing.T) {
	clearConfigEnvironment(t)
	t.Setenv("TELEGRAM_CHAT_ID", "-1004301358956")
	t.Setenv("TELEGRAM_THREAD_ID", "127")
	t.Setenv("DESTINATIONS_JSON", `[{"chat_id":-1004301358956,"message_thread_id":132},{"chat_id":1099445144}]`)
	t.Setenv("ALLOWED_USER_IDS", "1099445144, 7")
	path := writeConfig(t, `{"telegram_bot_token":"t","gateway_api_key":"k","destinations":[{"chat_id":1}]}`)

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.TelegramThreadID != infraTopic {
		t.Errorf("TelegramThreadID = %d", cfg.TelegramThreadID)
	}
	want := []Destination{{ChatID: groupChat, MessageThreadID: tradeTopic}, {ChatID: privateChat}}
	if len(cfg.Destinations) != 2 || cfg.Destinations[0] != want[0] || cfg.Destinations[1] != want[1] {
		t.Errorf("Destinations = %v, want the variable's list", cfg.Destinations)
	}
	if len(cfg.AllowedUserIDs) != 2 || cfg.AllowedUserIDs[0] != privateChat || cfg.AllowedUserIDs[1] != 7 {
		t.Errorf("AllowedUserIDs = %v", cfg.AllowedUserIDs)
	}
}

func TestLoadConfigRejectsInvalidDestinations(t *testing.T) {
	tests := map[string]struct {
		file string
		vars map[string]string
	}{
		"negative topic":         {`"destinations":[{"chat_id":1,"message_thread_id":-1}]`, nil},
		"missing chat":           {`"destinations":[{"message_thread_id":3}]`, nil},
		"duplicate pair":         {`"destinations":[{"chat_id":1,"message_thread_id":3},{"chat_id":1,"message_thread_id":3}]`, nil},
		"thread without chat":    {`"telegram_thread_id":5`, nil},
		"negative default topic": {`"telegram_chat_id":1,"telegram_thread_id":-5`, nil},
		"non-positive user":      {`"allowed_user_ids":[0]`, nil},
		"bad thread variable":    {`"telegram_chat_id":1`, map[string]string{"TELEGRAM_THREAD_ID": "abc"}},
		"destinations not array": {`"telegram_chat_id":1`, map[string]string{"DESTINATIONS_JSON": `{"chat_id":1}`}},
		"bad users variable":     {`"telegram_chat_id":1`, map[string]string{"ALLOWED_USER_IDS": "1,x"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			clearConfigEnvironment(t)
			for k, v := range tt.vars {
				t.Setenv(k, v)
			}
			path := writeConfig(t, `{"telegram_bot_token":"t","gateway_api_key":"k",`+tt.file+`}`)
			if _, err := LoadConfig(path); err == nil {
				t.Fatal("expected LoadConfig to fail")
			}
		})
	}
}

func TestMessageFromAllowedGroupIsForwarded(t *testing.T) {
	receiver := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{
		TelegramChatID: privateChat,
		Destinations:   []Destination{{ChatID: groupChat, MessageThreadID: tradeTopic}},
		MessageRoutes:  MessageRoutes{Default: receiver.server.URL},
	})

	gw.HandleRawUpdate([]byte(messageUpdate("-1004301358956", "hello")))
	gw.HandleRawUpdate([]byte(messageUpdate("1099445144", "hello")))
	gw.HandleRawUpdate([]byte(messageUpdate("42", "hello")))

	if receiver.calls() != 2 {
		t.Fatalf("expected the group and the default chat forwarded, got %d calls", receiver.calls())
	}
}

func TestMessageFromUserOutsideAllowlistIsDropped(t *testing.T) {
	receiver := newMessageReceiver(t)
	gw := newMessageGateway(t, &Config{
		AllowedUserIDs: []int64{6},
		MessageRoutes:  MessageRoutes{Default: receiver.server.URL},
	})
	gw.HandleRawUpdate([]byte(messageUpdate("10", "hello"))) // sent by user 5
	if receiver.calls() != 0 {
		t.Fatalf("expected the message dropped, got %d calls", receiver.calls())
	}

	gw.Config.AllowedUserIDs = []int64{5}
	gw.HandleRawUpdate([]byte(messageUpdate("10", "hello")))
	if receiver.calls() != 1 {
		t.Fatalf("expected the allowed user forwarded, got %d calls", receiver.calls())
	}
}

// callbackGateway returns a gateway that records the text of every answerCallbackQuery.
func callbackGateway(t *testing.T, cfg *Config) (*Gateway, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var answers []string
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/answerCallbackQuery") {
			mu.Lock()
			answers = append(answers, r.FormValue("text"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"test_bot"}}`))
	}))
	t.Cleanup(telegram.Close)
	bot, err := tgbotapi.NewBotAPIWithClient("mock-token", telegram.URL+"/bot%s/%s", http.DefaultClient)
	if err != nil {
		t.Fatalf("create bot: %v", err)
	}
	return &Gateway{Bot: bot, Config: cfg, Client: http.DefaultClient}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), answers...)
	}
}

func callbackFrom(chatID, userID int64) tgbotapi.Update {
	return tgbotapi.Update{UpdateID: 1, CallbackQuery: &tgbotapi.CallbackQuery{
		ID: "cb", Data: "rx:approve", From: &tgbotapi.User{ID: userID},
		Message: &tgbotapi.Message{MessageID: 3, Chat: &tgbotapi.Chat{ID: chatID}},
	}}
}

func TestCallbackFromAllowedGroupAndUser(t *testing.T) {
	receiver := newMessageReceiver(t)
	gw, answers := callbackGateway(t, &Config{
		TelegramChatID: privateChat,
		Destinations:   []Destination{{ChatID: groupChat, MessageThreadID: tradeTopic}},
		AllowedUserIDs: []int64{privateChat},
		Routes:         map[string]string{"rx": receiver.server.URL},
	})

	gw.HandleUpdate(callbackFrom(groupChat, privateChat))
	if receiver.calls() != 1 {
		t.Fatalf("expected the group callback forwarded, got %d calls", receiver.calls())
	}

	gw.HandleUpdate(callbackFrom(42, privateChat))
	gw.HandleUpdate(callbackFrom(groupChat, 99))
	if receiver.calls() != 1 {
		t.Fatalf("expected the other chat and the other user rejected, got %d calls", receiver.calls())
	}
	// The forwarded callback is answered too, with the receiver's empty text.
	got := answers()
	if len(got) != 3 || got[1] != "Unauthorized chat source" || got[2] != "You are not allowed to use this button" {
		t.Errorf("answers = %q", got)
	}
}
