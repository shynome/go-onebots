package onebot

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/shynome/go-onebots/internal/bot"
	"github.com/shynome/go-onebots/internal/eventlog"
	"github.com/shynome/go-onebots/internal/idmap"
	"github.com/shynome/go-onebots/internal/media"
)

// numberBinds 返回 openid -> 真实号码(群号 / QQ 号) 的对应关系
// 号码直接保存在 onebot_id_map 的记录上
func (c *BotContext) numberBinds(kind idmap.Kind) map[string]int64 {
	m, err := c.ids.Numbers(kind)
	if err != nil {
		return nil
	}
	return m
}

// openIDByNumber 用真实号码查 openid
// QQ 官方 API 只给 openid, 号码只能靠管理员在 onebot_id_map 里填
func (c *BotContext) openIDByNumber(kind idmap.Kind, number int64, label string) (string, error) {
	openid, err := c.ids.OpenIDByNumber(kind, number)
	if err != nil {
		return "", errors.New("未知的 " + label + ": " + itoa(number) +
			", 既不是已有的映射 id, 也没有在 onebot_id_map 里给对应记录填 qq_number")
	}
	return openid, nil
}

type lookupParams struct {
	UserID    flexInt `json:"user_id"`
	GroupID   flexInt `json:"group_id"`
	MessageID flexInt `json:"message_id"`
	// NoCache 与 ZeroBot 的 no_cache 参数对齐, 用于强制刷新 bot_state
	NoCache bool `json:"no_cache"`
}

// remarkParams set_friend_remark / set_group_remark 的入参
// remark 为空串表示清除备注
type remarkParams struct {
	UserID  flexInt `json:"user_id"`
	GroupID flexInt `json:"group_id"`
	Remark  string  `json:"remark"`
}

// maxHistoryCount 历史消息接口单次返回上限
const maxHistoryCount = 100

// msgParams get_msg / get_group_msg_history / get_friend_msg_history 的入参
type msgParams struct {
	UserID     flexInt `json:"user_id"`
	MessageID  flexInt `json:"message_id"`
	GroupID    flexInt `json:"group_id"`
	MessageSeq flexInt `json:"message_seq"`
	Count      flexInt `json:"count"`
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// userProfile 从 idmap.extra 读取最后见到的用户资料
// QQ 官方没有成员信息接口, 只能返回消息里带过的快照
func (c *BotContext) userProfile(kind idmap.Kind, num int64) (nickname, card, role, remark string) {
	_, extra, err := c.ids.NumExtra(kind, num)
	if err != nil {
		return "用户" + itoa(num), "", "member", ""
	}

	nickname = asString(extra["nickname"])
	if nickname == "" {
		nickname = "用户" + itoa(num)
	}
	card = asString(extra["card"])
	role = asString(extra["role"])
	if role == "" {
		role = "member"
	}
	remark = asString(extra["remark"])
	return nickname, card, role, remark
}

// messageView 把记录的事件转成 OneBot get_msg 风格的对象
func messageView(ev wsEvent) map[string]any {
	view := map[string]any{
		"message_id":   ev.MessageID,
		"real_id":      ev.MessageID,
		"time":         ev.Time,
		"message_type": ev.MessageType,
		"sender":       ev.Sender,
		"message":      ev.Message,
		"raw_message":  ev.RawMessage,
	}
	if ev.GroupID != 0 {
		view["group_id"] = ev.GroupID
	}
	if ev.UserID != 0 {
		view["user_id"] = ev.UserID
	}
	return view
}

func decodeMessage(data []byte) (wsEvent, bool) {
	var ev wsEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return ev, false
	}
	return ev, true
}

// getMsg 从事件日志里按 message_id 找回原消息
// 只能查到保留期内的消息, 超过 logs.maxDays 会被清理
func (c *BotContext) getMsg(p msgParams) actionResponse {
	messageID := p.MessageID.Int64()
	if messageID == 0 {
		return failResponse(1400, "message_id 不能为空")
	}
	if _, _, err := c.ids.MessageExtra(messageID); err != nil {
		return failResponse(1400, "未知的 message_id: "+itoa(messageID))
	}

	data, err := c.log.MessageByID(messageID)
	if err != nil {
		if errors.Is(err, eventlog.ErrNotFound) {
			return failResponse(1400, "未找到该消息, 可能已超过保留期")
		}
		return failResponse(1200, "查询消息失败: "+err.Error())
	}

	ev, ok := decodeMessage(data)
	if !ok {
		return failResponse(1200, "解析消息失败")
	}
	c.resolveEventMedia(&ev)
	return okResponse(messageView(ev))
}

// resolveEventMedia 把历史消息里的 media:// 引用换成新的中转媒体链接
// 预签名链接有有效期, 所以每次读取时重新生成
func (c *BotContext) resolveEventMedia(ev *wsEvent) {
	if c.mgr == nil || c.mgr.app == nil {
		return
	}
	var store *media.Store
	resolveMediaRefs(ev.Message, func(id string) (media.Media, error) {
		if store == nil {
			store = media.New(c.mgr.app)
		}
		m, err := store.Resolve(id)
		if err != nil {
			c.logger.Debug("历史消息引用的中转媒体已不存在", "bot", c.botID, "media", id, "error", err)
			return media.Media{}, err
		}
		return m, nil
	})
}

// getGroupMsgHistory 返回群消息历史, 按时间升序
func (c *BotContext) getGroupMsgHistory(p msgParams) actionResponse {
	groupID := p.GroupID.Int64()
	if groupID == 0 {
		return failResponse(1400, "group_id 不能为空")
	}

	data, err := c.log.GroupHistory(groupID, p.MessageSeq.Int64(), historyCount(p.Count))
	if err != nil {
		return failResponse(1200, "查询群历史失败: "+err.Error())
	}
	return okResponse(map[string]any{"messages": c.messageViews(data)})
}

// getFriendMsgHistory 返回与某个用户的私聊历史, 按时间升序
func (c *BotContext) getFriendMsgHistory(p msgParams) actionResponse {
	userID := p.UserID.Int64()
	if userID == 0 {
		return failResponse(1400, "user_id 不能为空")
	}

	data, err := c.log.PrivateHistory(userID, p.MessageSeq.Int64(), historyCount(p.Count))
	if err != nil {
		return failResponse(1200, "查询私聊历史失败: "+err.Error())
	}
	return okResponse(map[string]any{"messages": c.messageViews(data)})
}

func historyCount(n flexInt) int {
	count := int(n.Int64())
	if count <= 0 {
		count = 20
	}
	if count > maxHistoryCount {
		count = maxHistoryCount
	}
	return count
}

// messageViews 把事件转成 OneBot get_msg 风格的对象, 顺带刷新中转媒体链接
func (c *BotContext) messageViews(data [][]byte) []map[string]any {
	msgs := make([]map[string]any, 0, len(data))
	for _, d := range data {
		if ev, ok := decodeMessage(d); ok {
			c.resolveEventMedia(&ev)
			msgs = append(msgs, messageView(ev))
		}
	}
	return msgs
}

func (c *BotContext) getStrangerInfo(p lookupParams) actionResponse {
	userID := p.UserID.Int64()
	nickname, _, _, remark := c.userProfile(idmap.KindUser, userID)
	return okResponse(map[string]any{
		"user_id":  userID,
		"nickname": nickname,
		"remark":   remark,
		"sex":      "unknown",
		"age":      0,
	})
}

func (c *BotContext) getGroupMemberInfo(p lookupParams) actionResponse {
	userID := p.UserID.Int64()
	nickname, card, role, _ := c.userProfile(idmap.KindUser, userID)
	return okResponse(map[string]any{
		"group_id":       p.GroupID.Int64(),
		"user_id":        userID,
		"nickname":       nickname,
		"card":           card,
		"role":           role,
		"sex":            "unknown",
		"age":            0,
		"join_time":      0,
		"last_sent_time": 0,
	})
}

// groupBotState 机器人在群里的状态(bot_state 接口)
type groupBotState struct {
	Role           string
	AllowProactive bool
	RecvMsgSetting string
}

func groupBotStateFromExtra(extra map[string]any) *groupBotState {
	if extra == nil {
		return nil
	}
	role := asString(extra["member_role"])
	if role == "" {
		return nil
	}
	allow, _ := extra["allow_proactive_msg"].(bool)
	return &groupBotState{
		Role:           role,
		AllowProactive: allow,
		RecvMsgSetting: asString(extra["recv_msg_setting"]),
	}
}

// fetchGroupBotState 实时查询机器人群内状态
// 注意: 该接口只对白名单机器人开放, 否则返回 11253
func (c *BotContext) fetchGroupBotState(openid string) (*groupBotState, error) {
	instance, ok := bot.Get(c.botID)
	if !ok {
		return nil, errors.New("机器人未运行")
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	state, err := instance.Client().BotState(ctx, openid)
	if err != nil {
		return nil, err
	}
	return &groupBotState{
		Role:           state.MemberRole,
		AllowProactive: state.AllowProactiveMsg,
		RecvMsgSetting: state.RecvMsgSetting,
	}, nil
}

func (c *BotContext) getGroupInfo(p lookupParams) actionResponse {
	groupID := p.GroupID.Int64()

	openid, extra, err := c.ids.NumExtra(idmap.KindGroup, groupID)
	if err != nil {
		// 也允许传填写过的真实群号
		openid, err = c.ids.OpenIDByNumber(idmap.KindGroup, groupID)
		if err != nil {
			return failResponse(1400, "未知的 group_id: "+itoa(groupID)+", 需要先收到该群的消息")
		}
		extra = nil
	}

	state := groupBotStateFromExtra(extra)
	if state == nil || p.NoCache {
		fetched, ferr := c.fetchGroupBotState(openid)
		if ferr != nil {
			c.logger.Debug("查询机器人群内状态失败", "bot", c.botID, "group", openid, "error", ferr)
		} else {
			state = fetched
			c.ids.SetExtra(idmap.KindGroup, openid, map[string]any{
				"allow_proactive_msg": fetched.AllowProactive,
				"member_role":         fetched.Role,
				"recv_msg_setting":    fetched.RecvMsgSetting,
			})
		}
	}

	// 官方没有群信息接口, 群名无法获取
	res := map[string]any{
		"group_id":         groupID,
		"group_name":       "",
		"member_count":     0,
		"max_member_count": 0,
	}
	if state != nil {
		res["bot_role"] = state.Role
		res["allow_proactive_msg"] = state.AllowProactive
		res["recv_msg_setting"] = state.RecvMsgSetting
	}
	return okResponse(res)
}

func (c *BotContext) getGroupList() actionResponse {
	nums, err := c.ids.ListNums(idmap.KindGroup)
	if err != nil {
		return failResponse(1200, "读取群列表失败: "+err.Error())
	}

	binds := c.numberBinds(idmap.KindGroup)
	list := make([]map[string]any, 0, len(nums))
	for _, n := range nums {
		gid := n
		if openid, _, err := c.ids.NumExtra(idmap.KindGroup, n); err == nil {
			// 已绑定真实群号的群对外统一用群号
			if qq, ok := binds[openid]; ok {
				gid = qq
			}
		}
		list = append(list, map[string]any{"group_id": gid, "group_name": ""})
	}
	return okResponse(list)
}

// getFriendList 从 idmap 用户记录生成好友列表
// QQ 官方没有好友列表接口, 只能返回"见过的好友": 收到过 FRIEND_ADD 或私聊过
func (c *BotContext) getFriendList() actionResponse {
	peers, err := c.ids.List(idmap.KindUser)
	if err != nil {
		return failResponse(1200, "读取好友列表失败: "+err.Error())
	}

	binds := c.numberBinds(idmap.KindUser)
	list := make([]map[string]any, 0, len(peers))
	for _, peer := range peers {
		if asString(peer.Extra["friend"]) != "on" && asString(peer.Extra["scene"]) != "private" {
			continue
		}
		uid := peer.Num
		if qq, ok := binds[peer.OpenID]; ok {
			uid = qq
		}
		nickname := asString(peer.Extra["nickname"])
		if nickname == "" {
			nickname = "用户" + itoa(uid)
		}
		list = append(list, map[string]any{
			"user_id":  uid,
			"nickname": nickname,
			"remark":   asString(peer.Extra["remark"]),
		})
	}
	return okResponse(list)
}

// openIDByAnyNumber 先用映射号反查, 再退回管理员在记录上填写的真实号码
func (c *BotContext) openIDByAnyNumber(kind idmap.Kind, number int64) (string, error) {
	if openid, _, err := c.ids.NumExtra(kind, number); err == nil {
		return openid, nil
	}
	return c.ids.OpenIDByNumber(kind, number)
}

func (c *BotContext) setFriendRemark(p remarkParams) actionResponse {
	return c.setRemark(idmap.KindUser, p.UserID, "user_id", p.Remark)
}

func (c *BotContext) setGroupRemark(p remarkParams) actionResponse {
	return c.setRemark(idmap.KindGroup, p.GroupID, "group_id", p.Remark)
}

// setRemark 写入本地备注, remark 为空串表示清除
// QQ 官方没有备注接口, 这里存在 idmap.extra 里, 只是本实现的数据, 不会同步到 QQ
func (c *BotContext) setRemark(kind idmap.Kind, num flexInt, label, remark string) actionResponse {
	if num.Int64() == 0 {
		return failResponse(1400, label+" 不能为空")
	}
	openid, err := c.openIDByAnyNumber(kind, num.Int64())
	if err != nil {
		return failResponse(1400, "未知的 "+label+": "+itoa(num.Int64())+
			", 需要先收到该对象的消息, 或在 onebot_id_map 里给它填上对应号码")
	}
	if err := c.ids.SetExtraExact(kind, openid, map[string]any{"remark": remark}); err != nil {
		return failResponse(1200, "写入备注失败: "+err.Error())
	}
	return okResponse(nil)
}

// getGroupMemberList 用事件缓存里见过的群成员生成成员列表
// QQ 官方没有成员列表接口, 从未发过言的成员查不到
func (c *BotContext) getGroupMemberList(p lookupParams) actionResponse {
	groupID := p.GroupID.Int64()
	if groupID == 0 {
		return failResponse(1400, "group_id 不能为空")
	}

	nums, err := c.log.GroupMemberIDs(groupID)
	if err != nil {
		return failResponse(1200, "查询群成员失败: "+err.Error())
	}
	peers, err := c.ids.List(idmap.KindUser)
	if err != nil {
		return failResponse(1200, "读取用户资料失败: "+err.Error())
	}

	byNum := make(map[int64]idmap.Peer, len(peers))
	for _, peer := range peers {
		byNum[peer.Num] = peer
	}

	list := make([]map[string]any, 0, len(nums))
	for _, num := range nums {
		var extra map[string]any
		if peer, ok := byNum[num]; ok {
			extra = peer.Extra
		}
		nickname := asString(extra["nickname"])
		if nickname == "" {
			nickname = "用户" + itoa(num)
		}
		role := asString(extra["role"])
		if role == "" {
			role = "member"
		}
		list = append(list, map[string]any{
			"group_id":       groupID,
			"user_id":        num,
			"nickname":       nickname,
			"card":           asString(extra["card"]),
			"role":           role,
			"sex":            "unknown",
			"age":            0,
			"join_time":      0,
			"last_sent_time": 0,
		})
	}
	return okResponse(list)
}

func (c *BotContext) deleteMsg(ctx context.Context, b *bot.Bot, p lookupParams) actionResponse {
	messageID := p.MessageID.Int64()
	messageOpenID, extra, err := c.ids.MessageExtra(messageID)
	if err != nil {
		return failResponse(1400, "未知的 message_id: "+itoa(messageID))
	}

	scene := asString(extra["scene"])
	target := asString(extra["target"])

	var derr error
	switch scene {
	case "group":
		derr = b.Client().DeleteGroupMessage(ctx, target, messageOpenID)
	case "private":
		derr = b.Client().DeleteUserMessage(ctx, target, messageOpenID)
	default:
		return failResponse(1400, "消息缺少场景信息, 无法撤回: "+itoa(messageID))
	}

	if derr != nil {
		c.logger.Warn("撤回消息失败", "bot", c.botID, "message_id", messageID, "error", derr)
		return failResponse(1200, "撤回失败: "+derr.Error())
	}
	return okResponse(nil)
}
