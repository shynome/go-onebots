package onebot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/pocketbase/pocketbase/tools/types"
	"github.com/shynome/go-onebots/db"
	"github.com/shynome/go-onebots/internal/bot"
	"github.com/shynome/go-onebots/internal/idmap"
	"github.com/shynome/go-onebots/internal/qqbot"
)

const (
	// commandWebhookTimeout webhook 超时, 需远小于 QQ 被动回复的 5 分钟窗口
	commandWebhookTimeout = 10 * time.Second
	// commandWebhookMaxBody webhook 响应体上限
	commandWebhookMaxBody = 1 << 20
	// commandErrorPreview 错误日志里附带的响应体长度
	commandErrorPreview = 500
)

type commandConfig struct {
	webhook  string
	commands []string
}

// commandEvent 发给指令 webhook 的请求体
// 同时带 OneBot 的 int64 id 与 QQ 原始 openid, 便于外部服务自行选择
type commandEvent struct {
	BotID       string          `json:"bot_id"`
	Time        int64           `json:"time"`
	Scene       string          `json:"scene"`
	SubType     string          `json:"sub_type,omitempty"`
	SelfID      int64           `json:"self_id"`
	UserID      int64           `json:"user_id"`
	GroupID     int64           `json:"group_id,omitempty"`
	UserOpenID  string          `json:"user_openid"`
	GroupOpenID string          `json:"group_openid,omitempty"`
	MessageID   string          `json:"message_id"`
	Message     string          `json:"message"`
	Command     string          `json:"command"`
	Args        string          `json:"args,omitempty"`
	Sender      *wsSender       `json:"sender,omitempty"`
	Raw         json.RawMessage `json:"raw,omitempty"`
}

// parseCommands 把 commands 字段解析成指令名列表
// 兼容 PocketBase 的 JSONRaw / string / []byte, 并去掉手误写进去的前导 /
func parseCommands(raw any) []string {
	var data []byte
	switch v := raw.(type) {
	case types.JSONRaw:
		data = v
	case string:
		data = []byte(v)
	case []byte:
		data = v
	case nil:
		return nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		data = b
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}

	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return nil
	}

	commands := make([]string, 0, len(list))
	for _, item := range list {
		item = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item), "/"))
		if item != "" {
			commands = append(commands, item)
		}
	}
	return commands
}

// parseCommand 从 /cmd args 形式的文本里取出指令名与参数
// 只匹配配置里出现过的指令, 大小写敏感; 指令名必须完整, /pingx 不会命中 ping
func parseCommand(content string, commands []string) (cmd, args string, ok bool) {
	content = strings.TrimSpace(content)
	if !strings.HasPrefix(content, "/") || len(content) < 2 {
		return "", "", false
	}

	rest := content[1:]
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		cmd = rest[:i]
		args = strings.TrimSpace(rest[i:])
	} else {
		cmd = rest
	}
	if cmd == "" {
		return "", "", false
	}
	for _, c := range commands {
		if c == cmd {
			return cmd, args, true
		}
	}
	return "", "", false
}

func (c *BotContext) loadCommandConfig() commandConfig {
	rec, err := c.mgr.app.FindRecordById(db.TableQQBots, c.botID)
	if err != nil {
		c.logger.Warn("读取机器人指令配置失败", "bot", c.botID, "error", err)
		return commandConfig{}
	}
	return commandConfig{
		webhook:  strings.TrimSpace(rec.GetString("webhook")),
		commands: parseCommands(rec.Get("commands")),
	}
}

// commandFor 判断消息是否命中已配置的指令
// 只对 /xxx 开头的消息查库, 普通消息不产生额外开销
func (c *BotContext) commandFor(content string) (commandConfig, string, string, bool) {
	content = strings.TrimSpace(content)
	if !strings.HasPrefix(content, "/") {
		return commandConfig{}, "", "", false
	}

	cfg := c.loadCommandConfig()
	if cfg.webhook == "" || len(cfg.commands) == 0 {
		return commandConfig{}, "", "", false
	}
	cmd, args, ok := parseCommand(content, cfg.commands)
	if !ok {
		return commandConfig{}, "", "", false
	}
	return cfg, cmd, args, true
}

func (c *BotContext) commandEventPrivate(msg qqbot.C2CMessage, selfNum int64, raw json.RawMessage) commandEvent {
	openid := msg.Author.OpenID()
	userNum := c.userNumByOpenID(openid)
	return commandEvent{
		BotID:      c.botID,
		Time:       eventTime(msg.Timestamp),
		Scene:      "private",
		SubType:    "friend",
		SelfID:     selfNum,
		UserID:     userNum,
		UserOpenID: openid,
		MessageID:  msg.ID,
		Message:    StripMention(msg.Content),
		Sender: &wsSender{
			UserID:   userNum,
			Nickname: displayName(msg.Author, userNum),
			Sex:      "unknown",
		},
		Raw: append(json.RawMessage(nil), raw...),
	}
}

func (c *BotContext) commandEventGroup(msg qqbot.GroupATMessage, selfNum int64, raw json.RawMessage) commandEvent {
	openid := msg.Author.OpenID()
	userNum := c.userNumByOpenID(openid)
	role := msg.Author.MemberRole
	if role == "" {
		role = "member"
	}
	return commandEvent{
		BotID:       c.botID,
		Time:        eventTime(msg.Timestamp),
		Scene:       "group",
		SubType:     "normal",
		SelfID:      selfNum,
		UserID:      userNum,
		GroupID:     c.groupNumByOpenID(msg.GroupOpenID),
		UserOpenID:  openid,
		GroupOpenID: msg.GroupOpenID,
		MessageID:   msg.ID,
		Message:     StripMention(msg.Content),
		Sender: &wsSender{
			UserID:   userNum,
			Nickname: displayName(msg.Author, userNum),
			Card:     msg.Author.MemberNickname,
			Role:     role,
			Sex:      "unknown",
		},
		Raw: append(json.RawMessage(nil), raw...),
	}
}

func (c *BotContext) userNumByOpenID(openid string) int64 {
	num, err := c.ids.Num(idmap.KindUser, openid)
	if err != nil {
		return 0
	}
	if qq, ok := c.numberBinds(idmap.KindUser)[openid]; ok {
		return qq
	}
	return num
}

func (c *BotContext) groupNumByOpenID(openid string) int64 {
	num, err := c.ids.Num(idmap.KindGroup, openid)
	if err != nil {
		return 0
	}
	if qq, ok := c.numberBinds(idmap.KindGroup)[openid]; ok {
		return qq
	}
	return num
}

// runCommand 异步处理指令, 避免 webhook 的耗时阻塞 QQ 网关事件循环
// webhook 失败或回复发送失败时, 把消息交回普通流程(写入事件日志并广播)
func (c *BotContext) runCommand(cfg commandConfig, ev commandEvent, fallback func()) {
	go func() {
		if err := c.handleCommand(cfg.webhook, ev); err != nil {
			c.logger.Error("指令 webhook 处理失败, 消息按普通消息记录",
				"bot", c.botID, "command", ev.Command,
				"webhook", cfg.webhook, "error", err)
			fallback()
		}
	}()
}

func (c *BotContext) handleCommand(webhook string, ev commandEvent) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("序列化指令事件失败: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), commandWebhookTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("创建 webhook 请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("请求 webhook 失败: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, commandWebhookMaxBody+1))
	if err != nil {
		return fmt.Errorf("读取 webhook 响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("webhook 返回 HTTP %d: %s", resp.StatusCode, previewBody(data))
	}
	if len(data) > commandWebhookMaxBody {
		return fmt.Errorf("webhook 响应超过 %d 字节上限", commandWebhookMaxBody)
	}

	segs, err := ParseSegments(data)
	if err != nil {
		return fmt.Errorf("webhook 响应不是合法的 OneBot 消息: %w", err)
	}
	if len(segs) == 0 {
		c.logger.Warn("webhook 返回 200 但消息为空, 跳过回复",
			"bot", c.botID, "command", ev.Command)
		return nil
	}

	b, ok := bot.Get(c.botID)
	if !ok {
		return fmt.Errorf("机器人未运行")
	}
	return c.sendPassiveReply(context.Background(), b, ev, segs)
}

func previewBody(data []byte) string {
	s := strings.TrimSpace(string(data))
	if len(s) > commandErrorPreview {
		return s[:commandErrorPreview] + "..."
	}
	return s
}

// sendPassiveReply 直接把 webhook 返回的消息作为被动回复发出
// 不写 onebot_events / onebot_outbox, 也不广播给 OneBot 客户端
func (c *BotContext) sendPassiveReply(ctx context.Context, b *bot.Bot, ev commandEvent, segs []Segment) error {
	if ev.MessageID == "" {
		return fmt.Errorf("缺少被动回复的 msg_id")
	}

	out, skipped := c.buildOutbounds(segs, ev.Scene)
	c.logSkipped(skipped)
	if len(out) == 0 {
		return fmt.Errorf("webhook 返回的消息没有可发送内容")
	}
	if len(out) > maxOutbounds {
		out = out[:maxOutbounds]
	}

	target := ev.UserOpenID
	if ev.Scene == "group" {
		target = ev.GroupOpenID
	}

	for i := range out {
		req, err := c.buildPassiveRequest(ctx, b, ev.Scene, target, &out[i], ev.MessageID, i+1)
		if err != nil {
			return err
		}
		res, err := c.sendQQMessage(ctx, b, ev.Scene, target, req)
		if err != nil {
			return fmt.Errorf("被动回复失败: %w", err)
		}
		if res.ID == "" {
			continue
		}
		// 登记发出的消息 id, 让回流事件被 isSelfMessage 过滤掉
		// 只写 id 映射, 不写聊天记录
		if _, err := c.ids.MessageNum(res.ID, map[string]any{"scene": ev.Scene, "target": target}); err != nil {
			c.logger.Warn("登记被动回复消息 id 失败", "bot", c.botID, "error", err)
		}
	}
	return nil
}

// buildPassiveRequest 按出站消息构造 QQ 请求, 并带上被动回复凭证
func (c *BotContext) buildPassiveRequest(ctx context.Context, b *bot.Bot, scene, openid string, ob *outbound, msgID string, seq int) (qqbot.SendMessageRequest, error) {
	if err := c.prepareOutbound(ctx, ob); err != nil {
		return qqbot.SendMessageRequest{}, err
	}

	req := qqbot.SendMessageRequest{
		MsgType: qqbot.MsgTypeText,
		Content: ob.content,
	}

	switch {
	case ob.markdown != "":
		req.MsgType = qqbot.MsgTypeMarkdown
		req.Content = ""
		req.Markdown = &qqbot.Markdown{Content: ob.markdown}
	case len(ob.segments) > 0:
		md, err := c.markdownFromSegments(ctx, ob.segments)
		if err != nil {
			return qqbot.SendMessageRequest{}, err
		}
		req.MsgType = qqbot.MsgTypeMarkdown
		req.Content = ""
		req.Markdown = &qqbot.Markdown{Content: md}
	case ob.media != nil:
		fileURL, err := c.resolveMediaURL(ctx, *ob.media)
		if err != nil {
			return qqbot.SendMessageRequest{}, err
		}
		up, err := c.uploadMediaToQQ(ctx, b, scene, openid, qqbot.UploadRequest{
			FileType: fileTypeOf(ob.media.kind),
			URL:      fileURL,
		})
		if err != nil {
			return qqbot.SendMessageRequest{}, fmt.Errorf("上传媒体到 QQ 失败: %w", err)
		}
		req.MsgType = qqbot.MsgTypeMedia
		req.Media = &qqbot.Media{FileInfo: up.FileInfo}
	}

	if len(ob.keyboard) > 0 {
		req.Keyboard = ob.keyboard
	}
	req.MsgID = msgID
	req.MsgSeq = seq
	return req, nil
}
