package onebot

import (
	"encoding/json"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/shynome/go-onebots/db"
	_ "github.com/shynome/go-onebots/db/migrations"
	"github.com/shynome/go-onebots/internal/eventlog"
	"github.com/shynome/go-onebots/internal/idmap"
)

func newTestContext(t *testing.T) *BotContext {
	t.Helper()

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
	if err := app.Save(rec); err != nil {
		t.Fatal(err)
	}

	return &BotContext{
		botID: rec.Id,
		ids:   idmap.New(app, rec.Id),
		log:   eventlog.New(app, rec.Id),
	}
}

func appendTestEvent(t *testing.T, c *BotContext, ev wsEvent) {
	t.Helper()

	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.log.Append(eventlog.Record{
		Seq:         ev.MessageID,
		MessageType: ev.MessageType,
		UserID:      ev.UserID,
		GroupID:     ev.GroupID,
		MessageID:   ev.MessageID,
		Data:        data,
		Delivered:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetFriendMsgHistory(t *testing.T) {
	c := newTestContext(t)
	appendTestEvent(t, c, wsEvent{MessageType: "private", UserID: 1001, MessageID: 1})
	appendTestEvent(t, c, wsEvent{MessageType: "private", UserID: 1001, MessageID: 2})
	appendTestEvent(t, c, wsEvent{MessageType: "private", UserID: 2002, MessageID: 3})

	resp := c.getFriendMsgHistory(msgParams{UserID: 1001, Count: 1})
	if resp.Status != "ok" {
		t.Fatalf("期望 ok, 实际 %s: %s", resp.Status, resp.Message)
	}
	msgs := resp.Data.(map[string]any)["messages"].([]map[string]any)
	if len(msgs) != 1 {
		t.Fatalf("期望 1 条, 实际 %d 条", len(msgs))
	}
	if msgs[0]["message_id"] != int64(2) || msgs[0]["user_id"] != int64(1001) {
		t.Fatalf("返回了错误的消息: %+v", msgs[0])
	}
}

func TestGetFriendListFromCache(t *testing.T) {
	c := newTestContext(t)

	friendNum, _ := c.ids.Num(idmap.KindUser, "friend")
	c.ids.SetExtra(idmap.KindUser, "friend", map[string]any{"friend": "on", "nickname": "好友"})

	privateNum, _ := c.ids.Num(idmap.KindUser, "private")
	c.ids.SetExtra(idmap.KindUser, "private", map[string]any{"scene": "private", "nickname": "私聊过"})

	if _, err := c.ids.Num(idmap.KindUser, "stranger"); err != nil {
		t.Fatal(err)
	}

	resp := c.getFriendList()
	if resp.Status != "ok" {
		t.Fatalf("期望 ok, 实际 %s: %s", resp.Status, resp.Message)
	}
	list := resp.Data.([]map[string]any)
	if len(list) != 2 {
		t.Fatalf("期望 2 个好友, 实际 %d 个: %+v", len(list), list)
	}
	nums := map[int64]string{
		list[0]["user_id"].(int64): list[0]["nickname"].(string),
		list[1]["user_id"].(int64): list[1]["nickname"].(string),
	}
	if nums[friendNum] != "好友" || nums[privateNum] != "私聊过" {
		t.Fatalf("好友列表内容不对: %+v", nums)
	}
}

func TestGetGroupMemberListFromCache(t *testing.T) {
	c := newTestContext(t)

	memberNum, _ := c.ids.Num(idmap.KindUser, "member")
	c.ids.SetExtra(idmap.KindUser, "member", map[string]any{
		"nickname": "群友", "card": "名片", "role": "admin",
	})
	appendTestEvent(t, c, wsEvent{MessageType: "group", GroupID: 500, UserID: memberNum, MessageID: 1})
	appendTestEvent(t, c, wsEvent{MessageType: "group", GroupID: 500, UserID: 3003, MessageID: 2})
	appendTestEvent(t, c, wsEvent{MessageType: "private", UserID: 4004, MessageID: 3})

	resp := c.getGroupMemberList(lookupParams{GroupID: 500})
	if resp.Status != "ok" {
		t.Fatalf("期望 ok, 实际 %s: %s", resp.Status, resp.Message)
	}
	list := resp.Data.([]map[string]any)
	if len(list) != 2 {
		t.Fatalf("期望 2 个成员, 实际 %d 个: %+v", len(list), list)
	}
	byID := make(map[int64]map[string]any, len(list))
	for _, m := range list {
		byID[m["user_id"].(int64)] = m
	}
	member := byID[memberNum]
	if member["nickname"] != "群友" || member["card"] != "名片" || member["role"] != "admin" {
		t.Fatalf("成员资料不对: %+v", member)
	}
	unknown := byID[3003]
	if unknown == nil || unknown["role"] != "member" {
		t.Fatalf("缺少资料的成员输出不对: %+v", unknown)
	}
}

func TestSetFriendRemark(t *testing.T) {
	c := newTestContext(t)

	num, _ := c.ids.Num(idmap.KindUser, "friend")
	c.ids.SetExtra(idmap.KindUser, "friend", map[string]any{"friend": "on", "nickname": "好友"})

	resp := c.setFriendRemark(remarkParams{UserID: flexInt(num), Remark: "老同学"})
	if resp.Status != "ok" {
		t.Fatalf("期望 ok, 实际 %s: %s", resp.Status, resp.Message)
	}

	info := c.getStrangerInfo(lookupParams{UserID: flexInt(num)}).Data.(map[string]any)
	if info["remark"] != "老同学" {
		t.Fatalf("陌生人信息里的备注不对: %+v", info)
	}

	list := c.getFriendList().Data.([]map[string]any)
	if len(list) != 1 || list[0]["remark"] != "老同学" {
		t.Fatalf("好友列表里的备注不对: %+v", list)
	}

	// 备注不应被后续的昵称更新冲掉
	c.ids.SetExtra(idmap.KindUser, "friend", map[string]any{"nickname": "新昵称"})
	list = c.getFriendList().Data.([]map[string]any)
	if list[0]["remark"] != "老同学" || list[0]["nickname"] != "新昵称" {
		t.Fatalf("昵称更新影响了备注: %+v", list[0])
	}

	// 空串表示清除
	if resp := c.setFriendRemark(remarkParams{UserID: flexInt(num)}); resp.Status != "ok" {
		t.Fatalf("清除备注失败: %s", resp.Message)
	}
	list = c.getFriendList().Data.([]map[string]any)
	if list[0]["remark"] != "" {
		t.Fatalf("备注未被清除: %+v", list[0])
	}
}

func TestSetFriendRemarkUnknownUser(t *testing.T) {
	c := newTestContext(t)

	resp := c.setFriendRemark(remarkParams{UserID: 9999, Remark: "陌生人"})
	if resp.Status != "failed" || resp.RetCode != 1400 {
		t.Fatalf("期望 1400, 实际 %s / %d: %s", resp.Status, resp.RetCode, resp.Message)
	}
}

func TestSetGroupRemark(t *testing.T) {
	c := newTestContext(t)

	gid, _ := c.ids.Num(idmap.KindGroup, "group")

	resp := c.setGroupRemark(remarkParams{GroupID: flexInt(gid), Remark: "测试群"})
	if resp.Status != "ok" {
		t.Fatalf("期望 ok, 实际 %s: %s", resp.Status, resp.Message)
	}

	_, extra, err := c.ids.NumExtra(idmap.KindGroup, gid)
	if err != nil {
		t.Fatal(err)
	}
	if extra["remark"] != "测试群" {
		t.Fatalf("群备注未写入: %+v", extra)
	}
}
