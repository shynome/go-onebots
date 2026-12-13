package onebot

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/types"
	"github.com/shynome/go-onebots/db"
	_ "github.com/shynome/go-onebots/db/migrations"
	"github.com/shynome/go-onebots/internal/idmap"
)

func TestParseCommands(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want []string
	}{
		{"JSON 数组", types.JSONRaw(`["ping","help"]`), []string{"ping", "help"}},
		{"手误带前导斜杠", types.JSONRaw(`["/ping"," /help "]`), []string{"ping", "help"}},
		{"普通字符串", `["ping"]`, []string{"ping"}},
		{"空值", nil, nil},
		{"非法 JSON", types.JSONRaw(`{"ping":1}`), nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseCommands(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("期望 %v, 实际 %v", tc.want, got)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("期望 %v, 实际 %v", tc.want, got)
				}
			}
		})
	}
}

func TestParseCommand(t *testing.T) {
	commands := []string{"ping", "help"}

	cases := []struct {
		content   string
		wantCmd   string
		wantArgs  string
		wantMatch bool
	}{
		{" /ping ", "ping", "", true},
		{"/ping hello world", "ping", "hello world", true},
		{"/help", "help", "", true},
		{"/pingx", "", "", false},
		{"/Ping", "", "", false},
		{"ping", "", "", false},
		{"/", "", "", false},
		{"/ ping", "", "", false},
	}

	for _, tc := range cases {
		cmd, args, ok := parseCommand(tc.content, commands)
		if ok != tc.wantMatch || cmd != tc.wantCmd || args != tc.wantArgs {
			t.Fatalf("parseCommand(%q) = (%q, %q, %v), 期望 (%q, %q, %v)",
				tc.content, cmd, args, ok, tc.wantCmd, tc.wantArgs, tc.wantMatch)
		}
	}
}

func TestBuildPassiveRequestCarriesMessageID(t *testing.T) {
	c := &BotContext{}
	ob := outbound{segments: []Segment{textSegment("pong")}}

	req, err := c.buildPassiveRequest(context.Background(), nil, "private", "openid", &ob, "raw-msg-id", 2)
	if err != nil {
		t.Fatal(err)
	}
	if req.MsgID != "raw-msg-id" || req.MsgSeq != 2 {
		t.Fatalf("被动回复凭证未带上: msg_id=%q msg_seq=%d", req.MsgID, req.MsgSeq)
	}
	if req.Markdown == nil || req.Markdown.Content != "pong" {
		t.Fatalf("回复内容不正确: %+v", req.Markdown)
	}
}

func TestHandleCommandStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "busy")
	}))
	t.Cleanup(srv.Close)

	c := &BotContext{botID: "bot", logger: slog.Default()}
	err := c.handleCommand(srv.URL, commandEvent{Command: "ping"})
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("非 200 应返回错误, 实际: %v", err)
	}
}

func TestHandleCommandEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c := &BotContext{botID: "bot", logger: slog.Default()}
	if err := c.handleCommand(srv.URL, commandEvent{Command: "ping"}); err != nil {
		t.Fatalf("200 空响应不应回退, 实际: %v", err)
	}
}

func TestCommandForReadsBotConfig(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	col, err := app.FindCollectionByNameOrId(db.TableQQBots)
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	rec.Set("name", "test")
	rec.Set("app_id", "1")
	rec.Set("app_secret", "secret")
	rec.Set("webhook", "http://127.0.0.1:18080/command")
	rec.Set("commands", types.JSONRaw(`["ping","/help"]`))
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}

	c := &BotContext{
		mgr:    &Manager{app: app},
		botID:  rec.Id,
		ids:    idmap.New(app, rec.Id),
		logger: slog.Default(),
	}

	cfg, cmd, args, ok := c.commandFor("/ping hello")
	if !ok || cfg.webhook != "http://127.0.0.1:18080/command" || cmd != "ping" || args != "hello" {
		t.Fatalf("命中结果不正确: cfg=%+v cmd=%q args=%q ok=%v", cfg, cmd, args, ok)
	}
	if _, _, _, ok := c.commandFor("/nope"); ok {
		t.Fatal("未配置的指令不应命中")
	}

	rec.Set("webhook", "")
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := c.commandFor("/ping"); ok {
		t.Fatal("webhook 为空时不应命中")
	}
}
