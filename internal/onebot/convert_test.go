package onebot

import (
	"context"
	"log/slog"
	"testing"

	"github.com/shynome/go-onebots/internal/qqbot"
)

func TestAttachmentSegment(t *testing.T) {
	cases := []struct {
		name string
		att  qqbot.MessageAttachment
		want string
	}{
		{"标准图片类型", qqbot.MessageAttachment{ContentType: "image/jpeg", URL: "u"}, "image"},
		{"QQ 以 file 下发图片", qqbot.MessageAttachment{ContentType: "file", Filename: "a.JPG", URL: "u"}, "image"},
		{"语音", qqbot.MessageAttachment{ContentType: "voice", URL: "u"}, "record"},
		{"视频", qqbot.MessageAttachment{ContentType: "video/mp4", URL: "u"}, "video"},
		{"QQ 以 file 下发视频", qqbot.MessageAttachment{ContentType: "file", Filename: "a.mp4", URL: "u"}, "video"},
		{"普通文件", qqbot.MessageAttachment{ContentType: "file", Filename: "a.pdf", URL: "u"}, "file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := describeAttachment(tc.att)
			seg := info.segment()
			if seg.Type != tc.want {
				t.Fatalf("期望 %s, 实际 %s", tc.want, seg.Type)
			}
			if seg.Data["url"] != "u" {
				t.Fatalf("url 未透传: %v", seg.Data)
			}
		})
	}
}

func TestMentionsSelf(t *testing.T) {
	self := "SELF_OPENID"

	if !mentionsSelf([]qqbot.User{{MemberOpenID: self}}, self) {
		t.Fatal("应识别群成员 openid")
	}
	if !mentionsSelf([]qqbot.User{{ID: self}}, self) {
		t.Fatal("应识别 id")
	}
	if mentionsSelf([]qqbot.User{{MemberOpenID: "other"}}, self) {
		t.Fatal("不应识别其他用户")
	}
	if mentionsSelf(nil, self) {
		t.Fatal("空列表不应命中")
	}
	if mentionsSelf([]qqbot.User{{MemberOpenID: self}}, "") {
		t.Fatal("自身 openid 为空时不应命中")
	}
}

func TestBuildMessageSegments(t *testing.T) {
	// 没配 S3 时保留 QQ 原链接, 不阻塞事件构建
	c := &BotContext{logger: slog.New(slog.DiscardHandler)}
	segs := c.buildMessageSegments(context.Background(), "hello", []qqbot.MessageAttachment{
		{ContentType: "file", Filename: "a.jpg", URL: "u"},
	}, 100)

	if len(segs) != 3 {
		t.Fatalf("期望 3 段, 实际 %d", len(segs))
	}
	if segs[0].Type != "at" || segs[0].Data["qq"] != "100" {
		t.Fatalf("首段应为 at, 实际 %v", segs[0])
	}
	if segs[1].Type != "text" || segs[1].Data["text"] != "hello" {
		t.Fatalf("第二段应为 text, 实际 %v", segs[1])
	}
	if segs[2].Type != "image" {
		t.Fatalf("第三段应为 image, 实际 %v", segs[2])
	}
	if segs[2].Data["url"] != "u" || segs[2].Data["file"] != "u" {
		t.Fatalf("转存失败时应回退到 QQ 原链接: %v", segs[2])
	}
}

func TestDescribeAttachment(t *testing.T) {
	cases := []struct {
		att  qqbot.MessageAttachment
		kind string
		url  string
	}{
		{qqbot.MessageAttachment{ContentType: "image/png", URL: "u1"}, "image", "u1"},
		{qqbot.MessageAttachment{ContentType: "file", Filename: "a.JPG", URL: "u2"}, "image", "u2"},
		{qqbot.MessageAttachment{ContentType: "voice", VoiceWavURL: "w", URL: "u3"}, "record", "w"},
		{qqbot.MessageAttachment{ContentType: "voice", URL: "u4"}, "record", "u4"},
		{qqbot.MessageAttachment{ContentType: "video/mp4", URL: "u5"}, "video", "u5"},
		{qqbot.MessageAttachment{ContentType: "file", Filename: "a.zip", URL: "u6"}, "file", "u6"},
	}
	for _, c := range cases {
		info := describeAttachment(c.att)
		if info.kind != c.kind || info.url != c.url {
			t.Errorf("describeAttachment(%+v) = %s %s, 期望 %s %s", c.att, info.kind, info.url, c.kind, c.url)
		}
	}

	if info := describeAttachment(qqbot.MessageAttachment{ContentType: "file", URL: "u"}); info.name != "attachment" {
		t.Errorf("缺少文件名时应用占位名, 实际 %q", info.name)
	}
	if cq := describeAttachment(qqbot.MessageAttachment{
		ContentType: "file", Filename: "a.zip", URL: "u",
	}).cq(); cq != "file,name=a.zip]" {
		t.Errorf("file 段的 CQ 码应带文件名: %q", cq)
	}
}
