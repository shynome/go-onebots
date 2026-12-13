package onebot

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shynome/go-onebots/internal/idmap"
	"github.com/shynome/go-onebots/internal/qqbot"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// mentionRe 匹配 content 里的 @ 提及标记, 捕获组为被 @ 的 openid
var mentionRe = regexp.MustCompile(`<@!?([^>]+)>`)

// StripMention 去掉 content 里的 @ 标记
func StripMention(content string) string {
	return strings.TrimSpace(mentionRe.ReplaceAllString(content, ""))
}

type wsSender struct {
	UserID   int64  `json:"user_id"`
	Nickname string `json:"nickname"`
	Card     string `json:"card,omitempty"`
	Role     string `json:"role,omitempty"`
	Sex      string `json:"sex,omitempty"`
	Age      int    `json:"age,omitempty"`
}

// wsEvent OneBot v11 事件
type wsEvent struct {
	Time        int64     `json:"time"`
	SelfID      int64     `json:"self_id"`
	PostType    string    `json:"post_type"`
	MessageType string    `json:"message_type,omitempty"`
	SubType     string    `json:"sub_type,omitempty"`
	MessageID   int64     `json:"message_id,omitempty"`
	UserID      int64     `json:"user_id,omitempty"`
	GroupID     int64     `json:"group_id,omitempty"`
	RawMessage  string    `json:"raw_message,omitempty"`
	Font        int       `json:"font"`
	Sender      *wsSender `json:"sender,omitempty"`
	Message     []Segment `json:"message,omitempty"`
}

func eventTime(s string) int64 {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix()
	}
	return time.Now().Unix()
}

func displayName(a qqbot.Author, num int64) string {
	if a.Username != "" {
		return a.Username
	}
	if a.MemberNickname != "" {
		return a.MemberNickname
	}
	return "用户" + itoa(num)
}

// buildMessageSegments 把文本与附件拼成 OneBot 消息段
// selfNum 非 0 时在首位插入 at 机器人段(群聊需要, ZeroBot 靠它判断 IsToMe)
// 附件会先转存到 onebot_media, 段里只留 media:// 引用(QQ 链接 2 小时左右就失效)
func (c *BotContext) buildMessageSegments(ctx context.Context, content string, atts []qqbot.MessageAttachment, selfNum int64) []Segment {
	segs := make([]Segment, 0, len(atts)+2)
	if selfNum != 0 {
		segs = append(segs, atSegment(selfNum))
	}
	if content != "" {
		segs = append(segs, textSegment(content))
	}
	return append(segs, c.attachmentSegments(ctx, atts)...)
}

// attachmentSegments 附件转消息段并转存媒体
// 多个附件并发下载(限 inboundMirrorWorkers 路), 共用一个总预算
// 转存失败(未配 S3 / 下载失败 / 超限)时保留 QQ 原链接, 不阻塞事件投递
func (c *BotContext) attachmentSegments(ctx context.Context, atts []qqbot.MessageAttachment) []Segment {
	if len(atts) == 0 {
		return nil
	}
	mirrorCtx, cancel := context.WithTimeout(ctx, inboundMirrorBudget)
	defer cancel()

	segs := make([]Segment, len(atts))
	sem := make(chan struct{}, inboundMirrorWorkers)
	var wg sync.WaitGroup
	for i, a := range atts {
		info := describeAttachment(a)
		segs[i] = info.segment()
		if info.url == "" {
			continue
		}
		wg.Add(1)
		go func(i int, info attachmentInfo) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			ref, err := c.persistInbound(mirrorCtx, info)
			if err != nil {
				c.logger.Warn("入站媒体未能转存, 保留 QQ 原链接(短期失效)",
					"bot", c.botID, "kind", info.kind, "error", err)
				return
			}
			segs[i].Data["file"] = info.name
			segs[i].Data["url"] = ref
		}(i, info)
	}
	wg.Wait()
	return segs
}

func buildRawMessage(content string, atts []qqbot.MessageAttachment, selfNum int64) string {
	var sb strings.Builder
	if selfNum != 0 {
		sb.WriteString("[CQ:at,qq=" + itoa(selfNum) + "] ")
	}
	sb.WriteString(content)
	for _, a := range atts {
		sb.WriteString("[CQ:" + describeAttachment(a).cq())
	}
	return sb.String()
}

// QQ 在单聊里会以 content_type=file 下发图片/视频, 只能靠扩展名兜底判断
func isImageFilename(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".heic", ".heif":
		return true
	}
	return false
}

func isVideoFilename(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".mov", ".m4v", ".avi", ".mkv":
		return true
	}
	return false
}

// attachmentInfo 附件的 OneBot 段类型与来源
// 拆出来是为了让消息段与 CQ 码(raw_message)用同一份判断
type attachmentInfo struct {
	kind    string // image / record / video / file
	name    string // 文件名(空时占位), 段里的 file 与 CQ 码里都用它
	rawName string // QQ 给的原文件名, file 段额外需要的 name 字段
	url     string // QQ 下发的下载链接, 短期有效
	size    int64  // QQ 声明的大小, 用来在下载前挡掉超限文件
}

// describeAttachment 判断附件类型并取出下载链接
func describeAttachment(a qqbot.MessageAttachment) attachmentInfo {
	ct := strings.ToLower(a.ContentType)
	name := a.Filename
	if name == "" {
		name = "attachment"
	}

	switch {
	case strings.HasPrefix(ct, "image/") || (ct == "file" && isImageFilename(a.Filename)):
		return attachmentInfo{kind: "image", name: name, url: a.URL, size: a.Size}
	case ct == "voice" || strings.HasPrefix(ct, "audio/"):
		url := a.VoiceWavURL
		if url == "" {
			url = a.URL
		}
		return attachmentInfo{kind: "record", name: name, url: url, size: a.Size}
	case strings.HasPrefix(ct, "video/") || (ct == "file" && isVideoFilename(a.Filename)):
		return attachmentInfo{kind: "video", name: name, url: a.URL, size: a.Size}
	default:
		return attachmentInfo{kind: "file", name: name, url: a.URL, size: a.Size, rawName: a.Filename}
	}
}

// segment 生成 OneBot 消息段, url 未转存时 file 直接给 QQ 链接
func (a attachmentInfo) segment() Segment {
	data := map[string]string{"file": a.url, "url": a.url}
	if a.kind == "file" {
		data["name"] = a.rawName
	}
	return Segment{Type: a.kind, Data: data}
}

// cq 生成 raw_message 里的 CQ 码后缀
func (a attachmentInfo) cq() string {
	switch a.kind {
	case "file":
		return "file,name=" + a.name + "]"
	default:
		return a.kind + ",file=" + a.name + "]"
	}
}

func (c *BotContext) onPayload(p qqbot.Payload) {
	switch p.Event {
	case qqbot.EventReady:
		var ready qqbot.ReadyData
		if err := json.Unmarshal(p.Data, &ready); err != nil {
			c.logger.Warn("解析 READY 失败", "bot", c.botID, "error", err)
			return
		}
		num, err := c.ids.Num(idmap.KindSelf, ready.User.ID)
		if err != nil {
			c.logger.Warn("记录机器人自身 id 失败", "bot", c.botID, "error", err)
			return
		}
		c.setSelf(num, ready.User.Username, ready.User.ID)
	case qqbot.EventResumed:
		// resume 沿用上个 session, 自身信息不变, 无需重新记录
	case qqbot.EventC2CMessageCreate:
		c.handleC2C(p.Data)
	case qqbot.EventGroupATMessageCreate:
		// 群 @ 机器人, 必然发给机器人
		c.handleGroup(p.Data, true)
	case qqbot.EventGroupMessageCreate:
		// 群内全量消息, 是否 @ 机器人由 mentions 决定
		c.handleGroup(p.Data, false)
	case qqbot.EventGroupAddRobot:
		c.handleGroupManage(p.Data, "joined")
	case qqbot.EventGroupDelRobot:
		c.handleGroupManage(p.Data, "left")
	case qqbot.EventGroupMsgReceive:
		// 群管理员开启了机器人的通知(主动消息)
		c.handleGroupManage(p.Data, "notify_on")
	case qqbot.EventGroupMsgReject:
		// 群管理员关闭了机器人的通知(主动消息), 之后发消息会返回 40034105
		c.handleGroupManage(p.Data, "notify_off")
	case qqbot.EventC2CMsgReceive:
		c.handleC2CManage(p.Data, "proactive", "on")
	case qqbot.EventC2CMsgReject:
		c.handleC2CManage(p.Data, "proactive", "off")
	case qqbot.EventFriendAdd:
		c.handleC2CManage(p.Data, "friend", "on")
	case qqbot.EventFriendDel:
		c.handleC2CManage(p.Data, "friend", "off")
	default:
		// 未接入的事件只打 debug, 用得上时再实现
		c.logger.Debug("未处理的事件", "bot", c.botID, "event", p.Event, "data", string(p.Data))
	}
}

// handleC2CManage 记录用户级状态: 主动消息推送开关 / 好友关系
// 状态存在 onebot_id_map 的用户记录 extra 里
// proactive=on 表示用户允许机器人给他发主动消息, friend=on 表示还是好友
func (c *BotContext) handleC2CManage(data json.RawMessage, key, value string) {
	var ev qqbot.C2CManageEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		c.logger.Warn("解析单聊管理事件失败", "bot", c.botID, "key", key, "error", err)
		return
	}
	if ev.OpenID == "" {
		return
	}
	// 先把用户记进 idmap, 否则 SetExtra 找不到记录会静默丢弃
	if _, err := c.ids.Num(idmap.KindUser, ev.OpenID); err != nil {
		c.logger.Warn("记录用户状态失败, 无法分配用户 id", "bot", c.botID, "openid", ev.OpenID, "error", err)
		return
	}
	c.ids.SetExtra(idmap.KindUser, ev.OpenID, map[string]any{
		key:        value,
		"state_at": ev.Timestamp,
	})
	c.logger.Info("用户状态变更", "bot", c.botID, "openid", ev.OpenID, key, value)
}

// handleGroupManage 记录群状态变更: 机器人进出群 / 管理员开关通知(主动消息)
// 状态存在 onebot_id_map 的群记录 extra 里, 字段名 state
func (c *BotContext) handleGroupManage(data json.RawMessage, state string) {
	var ev qqbot.GroupManageEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		c.logger.Warn("解析群管理事件失败", "bot", c.botID, "state", state, "error", err)
		return
	}
	if ev.GroupOpenID == "" {
		return
	}
	// 先确保群记录存在(入群事件会早于第一条消息)
	if _, err := c.ids.Num(idmap.KindGroup, ev.GroupOpenID); err != nil {
		c.logger.Warn("记录群状态失败, 无法分配群 id", "bot", c.botID, "group", ev.GroupOpenID, "error", err)
		return
	}
	c.ids.SetExtra(idmap.KindGroup, ev.GroupOpenID, map[string]any{
		"state":     state,
		"op_member": ev.OpMemberOpenID,
		"state_at":  ev.Timestamp,
	})
	c.logger.Info("群状态变更", "bot", c.botID, "group", ev.GroupOpenID,
		"state", state, "op_member", ev.OpMemberOpenID)
}

// userOpenID 把 at 段里的真实 QQ 号换成 openid
// QQ 只给 openid, 号码与 openid 的对应关系存在 onebot_id_map
func (c *BotContext) userOpenID(qq string) (string, bool) {
	num, err := strconv.ParseInt(qq, 10, 64)
	if err != nil || num <= 0 {
		return "", false
	}
	openid, err := c.ids.OpenIDByNumber(idmap.KindUser, num)
	if err != nil || openid == "" {
		return "", false
	}
	return openid, true
}

// setSceneExtra 把 message_scene 完整存进消息的 extra
// msg_idx 单独存一份, 引用回复时直接用, 不用再反解 JSON
func setSceneExtra(extra map[string]any, sc qqbot.MessageScene) {
	if len(sc.Ext) == 0 {
		return
	}
	extra["message_scene"] = sc
	for _, s := range sc.Ext {
		if id, ok := strings.CutPrefix(s, "msg_idx="); ok {
			extra["msg_idx"] = id
		}
	}
}

// isSelfMessage 判断这条 QQ 消息是不是机器人自己发出去后回流的
// Author 里没有 bot 标记, 自己的 openid 在群里也与 READY 拿到的不同,
// 所以用「发送成功时登记过的 message_id」来判定
func (c *BotContext) isSelfMessage(messageID string) bool {
	return c.ids.HasMessage(messageID)
}

func (c *BotContext) handleC2C(data json.RawMessage) {
	var msg qqbot.C2CMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		c.logger.Warn("解析单聊消息失败", "bot", c.botID, "error", err)
		return
	}
	// 机器人自己发的消息会作为入站事件回流, 不能当成用户消息
	if c.isSelfMessage(msg.ID) {
		c.logger.Debug("跳过机器人自己发的单聊消息", "bot", c.botID, "message_id", msg.ID)
		return
	}
	if !c.firstSeen(msg.ID) {
		c.logger.Debug("跳过重复单聊消息", "bot", c.botID, "message_id", msg.ID)
		return
	}

	selfNum, _ := c.self()
	if selfNum == 0 {
		c.logger.Warn("机器人未就绪, 丢弃单聊消息", "bot", c.botID)
		return
	}

	if cfg, cmd, args, ok := c.commandFor(StripMention(msg.Content)); ok {
		ev := c.commandEventPrivate(msg, selfNum, data)
		ev.Command, ev.Args = cmd, args
		c.runCommand(cfg, ev, func() { c.emitC2C(msg, data) })
		return
	}

	c.emitC2C(msg, data)
}

// emitC2C 按普通消息处理: 分配 id、写事件日志并广播给 OneBot 客户端
func (c *BotContext) emitC2C(msg qqbot.C2CMessage, data json.RawMessage) {
	selfNum, _ := c.self()
	if selfNum == 0 {
		c.logger.Warn("机器人未就绪, 丢弃单聊消息", "bot", c.botID)
		return
	}

	openid := msg.Author.OpenID()
	userNum, err := c.ids.Num(idmap.KindUser, openid)
	if err != nil {
		c.logger.Warn("分配用户 id 失败", "bot", c.botID, "error", err)
		return
	}
	// 已填写真实 QQ 号时对外统一用真实号
	if qq, ok := c.numberBinds(idmap.KindUser)[openid]; ok {
		userNum = qq
	}
	msgExtra := map[string]any{"scene": "private", "target": openid}
	setSceneExtra(msgExtra, msg.MessageScene)
	msgNum, err := c.ids.MessageNum(msg.ID, msgExtra)
	if err != nil {
		c.logger.Warn("分配消息 id 失败", "bot", c.botID, "error", err)
		return
	}

	c.ids.SetExtra(idmap.KindUser, openid, map[string]any{
		"nickname": msg.Author.Username,
		"avatar":   msg.Author.Avatar,
		"scene":    "private",
	})
	if err := c.ids.SetUnionOpenID(idmap.KindUser, openid, msg.Author.UnionOpenID); err != nil {
		c.logger.Warn("记录 union_openid 失败", "bot", c.botID, "openid", openid, "error", err)
	}

	c.broadcast(wsEvent{
		Time:        eventTime(msg.Timestamp),
		SelfID:      selfNum,
		PostType:    "message",
		MessageType: "private",
		SubType:     "friend",
		MessageID:   msgNum,
		UserID:      userNum,
		RawMessage:  buildRawMessage(msg.Content, msg.Attachments, 0),
		Sender: &wsSender{
			UserID:   userNum,
			Nickname: displayName(msg.Author, userNum),
			Sex:      "unknown",
		},
		Message: c.buildMessageSegments(context.Background(), msg.Content, msg.Attachments, 0),
	}, data)
}

func (c *BotContext) handleGroup(data json.RawMessage, atEvent bool) {
	var msg qqbot.GroupATMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		c.logger.Warn("解析群消息失败", "bot", c.botID, "error", err)
		return
	}
	// 机器人自己发的消息会作为 GROUP_MESSAGE_CREATE 回流:
	// 既不能当入站事件(会重复记录并推给客户端), 也不能拿它的 msg_id 做被动回复
	if c.isSelfMessage(msg.ID) {
		c.logger.Debug("跳过机器人自己发的群消息", "bot", c.botID, "message_id", msg.ID)
		return
	}
	if !c.firstSeen(msg.ID) {
		c.logger.Debug("跳过重复群消息", "bot", c.botID, "message_id", msg.ID)
		return
	}

	selfNum, _ := c.self()
	if selfNum == 0 {
		c.logger.Warn("机器人未就绪, 丢弃群消息", "bot", c.botID)
		return
	}

	// 群指令只在 @ 机器人时触发, 避免全量消息模式下抢答普通聊天
	if atEvent || mentionsSelf(msg.Mentions, c.selfOpenIDStr()) {
		if cfg, cmd, args, ok := c.commandFor(StripMention(msg.Content)); ok {
			ev := c.commandEventGroup(msg, selfNum, data)
			ev.Command, ev.Args = cmd, args
			c.runCommand(cfg, ev, func() { c.emitGroup(msg, atEvent, data) })
			return
		}
	}

	c.emitGroup(msg, atEvent, data)
}

// emitGroup 按普通消息处理: 分配 id、写事件日志并广播给 OneBot 客户端
func (c *BotContext) emitGroup(msg qqbot.GroupATMessage, atEvent bool, data json.RawMessage) {
	selfNum, _ := c.self()
	if selfNum == 0 {
		c.logger.Warn("机器人未就绪, 丢弃群消息", "bot", c.botID)
		return
	}

	openid := msg.Author.OpenID()
	userNum, err := c.ids.Num(idmap.KindUser, openid)
	if err != nil {
		c.logger.Warn("分配用户 id 失败", "bot", c.botID, "error", err)
		return
	}
	groupNum, err := c.ids.Num(idmap.KindGroup, msg.GroupOpenID)
	if err != nil {
		c.logger.Warn("分配群 id 失败", "bot", c.botID, "error", err)
		return
	}
	// 已填写的真实号码优先
	binds := c.numberBinds(idmap.KindGroup)
	if qq, ok := binds[msg.GroupOpenID]; ok {
		groupNum = qq
	}
	msgExtra := map[string]any{"scene": "group", "target": msg.GroupOpenID}
	setSceneExtra(msgExtra, msg.MessageScene)
	msgNum, err := c.ids.MessageNum(msg.ID, msgExtra)
	if err != nil {
		c.logger.Warn("分配消息 id 失败", "bot", c.botID, "error", err)
		return
	}

	role := msg.Author.MemberRole
	if role == "" {
		role = "member"
	}
	c.ids.SetExtra(idmap.KindUser, openid, map[string]any{
		"nickname": msg.Author.Username,
		"card":     msg.Author.MemberNickname,
		"role":     role,
		"avatar":   msg.Author.Avatar,
		"group":    msg.GroupOpenID,
	})
	if err := c.ids.SetUnionOpenID(idmap.KindUser, openid, msg.Author.UnionOpenID); err != nil {
		c.logger.Warn("记录 union_openid 失败", "bot", c.botID, "openid", openid, "error", err)
	}
	segments := c.buildGroupSegments(msg, selfNum, atEvent)

	c.broadcast(wsEvent{
		Time:        eventTime(msg.Timestamp),
		SelfID:      selfNum,
		PostType:    "message",
		MessageType: "group",
		SubType:     "normal",
		MessageID:   msgNum,
		UserID:      userNum,
		GroupID:     groupNum,
		RawMessage:  rawFromSegments(segments),
		Font:        0,
		Sender: &wsSender{
			UserID:   userNum,
			Nickname: displayName(msg.Author, userNum),
			Card:     msg.Author.MemberNickname,
			Role:     role,
			Sex:      "unknown",
		},
		Message: segments,
	}, data)
}

// buildGroupSegments 把群消息 content 拆成 OneBot 消息段
// atEvent 为 true(GROUP_AT_MESSAGE_CREATE) 时保证带 at 机器人段;
// 全量消息(GROUP_MESSAGE_CREATE) 只在 mentions 里 @ 了机器人才带, 否则 IsToMe=false
func (c *BotContext) buildGroupSegments(msg qqbot.GroupATMessage, selfNum int64, atEvent bool) []Segment {
	segs := c.splitContent(msg.Content)

	toMe := atEvent || mentionsSelf(msg.Mentions, c.selfOpenIDStr())
	if toMe {
		hasAtSelf := false
		for _, s := range segs {
			if s.Type == "at" && s.Data["qq"] == itoa(selfNum) {
				hasAtSelf = true
				break
			}
		}
		if !hasAtSelf {
			segs = append([]Segment{atSegment(selfNum)}, segs...)
		}
	}

	segs = append(segs, c.attachmentSegments(context.Background(), msg.Attachments)...)
	return segs
}

// splitContent 把 <@openid> / <@all> 占位符转成 at 段
func (c *BotContext) splitContent(content string) []Segment {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}

	matches := mentionRe.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return []Segment{textSegment(content)}
	}

	segs := make([]Segment, 0, len(matches)*2+1)
	pushText := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			segs = append(segs, textSegment(s))
		}
	}

	last := 0
	for _, m := range matches {
		if m[0] > last {
			pushText(content[last:m[0]])
		}
		openid := content[m[2]:m[3]]
		switch {
		case openid == "all":
			segs = append(segs, Segment{Type: "at", Data: map[string]string{"qq": "all"}})
		default:
			if num, err := c.ids.Num(idmap.KindUser, openid); err == nil {
				segs = append(segs, atSegment(num))
			} else {
				pushText("<@" + openid + ">")
			}
		}
		last = m[1]
	}
	if last < len(content) {
		pushText(content[last:])
	}
	return segs
}

func mentionsSelf(mentions []qqbot.User, selfOpenID string) bool {
	if selfOpenID == "" {
		return false
	}
	for _, u := range mentions {
		if u.MemberOpenID == selfOpenID || u.UserOpenID == selfOpenID || u.ID == selfOpenID {
			return true
		}
	}
	return false
}

// rawFromSegments 生成 CQ 码形式的 raw_message, 仅用于日志与兼容
func rawFromSegments(segs []Segment) string {
	var sb strings.Builder
	for _, s := range segs {
		switch s.Type {
		case "text":
			sb.WriteString(s.Data["text"])
		case "at":
			sb.WriteString("[CQ:at,qq=" + s.Data["qq"] + "] ")
		case "image":
			sb.WriteString("[CQ:image]")
		case "record":
			sb.WriteString("[CQ:record]")
		case "video":
			sb.WriteString("[CQ:video]")
		case "file":
			sb.WriteString("[CQ:file,name=" + s.Data["name"] + "]")
		}
	}
	return sb.String()
}
