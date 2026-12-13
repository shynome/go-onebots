package onebot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/shynome/go-onebots/db"
	_ "github.com/shynome/go-onebots/db/migrations"
	"github.com/shynome/go-onebots/internal/media"
)

func TestMediaRefID(t *testing.T) {
	if got := mediaRefID("media://abc123"); got != "abc123" {
		t.Fatalf("mediaRefID = %q, 期望 abc123", got)
	}
	if got := mediaRefID("https://a/b.png"); got != "" {
		t.Fatalf("非引用应返回空串, 实际 %q", got)
	}
	if mediaRef("abc123") != "media://abc123" {
		t.Fatal("mediaRef 拼装错误")
	}
}

func TestRewriteSegmentMedia(t *testing.T) {
	segs := []Segment{
		{Type: "image", Data: map[string]string{"file": "base64://abc"}},
		{Type: "text", Data: map[string]string{"text": "hi"}},
		{Type: "image", Data: map[string]string{"file": "media://m1"}},
		{Type: "image", Data: map[string]string{"url": "http://nas/a.png"}},
	}

	var sources []string
	err := rewriteSegmentMedia(segs, func(src string) (string, error) {
		sources = append(sources, src)
		return "media://m2", nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(sources) != 2 || sources[0] != "base64://abc" || sources[1] != "http://nas/a.png" {
		t.Fatalf("应转存 base64 与仅带 url 的来源, 实际 %+v", sources)
	}
	if segs[0].Data["file"] != "media://m2" {
		t.Fatalf("base64 应换成引用: %+v", segs[0])
	}
	if segs[1].Data["text"] != "hi" {
		t.Fatalf("文本段不应改动: %+v", segs[1])
	}
	if segs[2].Data["file"] != "media://m1" {
		t.Fatalf("已解析的引用不应重复转存: %+v", segs[2])
	}
	if segs[3].Data["file"] != "media://m2" || segs[3].Data["url"] != "" {
		t.Fatalf("url 来源应改写成 file 引用并清掉 url: %+v", segs[3])
	}
}

func TestRewriteSegmentMediaError(t *testing.T) {
	segs := []Segment{{Type: "image", Data: map[string]string{"file": "base64://abc"}}}
	want := errors.New("未配置 S3")
	err := rewriteSegmentMedia(segs, func(src string) (string, error) {
		return "", want
	})
	if !errors.Is(err, want) {
		t.Fatalf("应透出转存错误, 实际 %v", err)
	}
}

func TestResolveMediaRefs(t *testing.T) {
	segs := []Segment{
		{Type: "image", Data: map[string]string{"file": "media://m1"}},
		{Type: "image", Data: map[string]string{"file": "https://a/b.png"}},
		{Type: "record", Data: map[string]string{"file": "media://gone"}},
		// 入站消息把引用放在 url 上, file 保持文件名
		{Type: "image", Data: map[string]string{"file": "a.png", "url": "media://m2"}},
	}

	resolveMediaRefs(segs, func(id string) (media.Media, error) {
		if id == "gone" {
			return media.Media{}, errors.New("已清理")
		}
		return media.Media{ID: id, Name: id + ".png", URL: "https://s3/" + id}, nil
	})

	if segs[0].Data["file"] != "m1.png" || segs[0].Data["url"] != "https://s3/m1" {
		t.Fatalf("file 应为文件名、url 应为可访问链接: %+v", segs[0])
	}
	if segs[1].Data["file"] != "https://a/b.png" {
		t.Fatalf("非引用不应改动: %+v", segs[1])
	}
	if segs[2].Data["file"] != "media://gone" {
		t.Fatalf("媒体已清理时应保留原引用: %+v", segs[2])
	}
	if segs[3].Data["file"] != "a.png" || segs[3].Data["url"] != "https://s3/m2" {
		t.Fatalf("url 上的引用应换成链接且保留文件名: %+v", segs[3])
	}
}

func TestHasMediaRefsAndClone(t *testing.T) {
	plain := []Segment{{Type: "text", Data: map[string]string{"text": "hi"}}}
	if hasMediaRefs(plain) {
		t.Fatal("纯文本不应判定为含引用")
	}

	withRef := []Segment{
		{Type: "text", Data: map[string]string{"text": "hi"}},
		{Type: "image", Data: map[string]string{"file": "a.png", "url": "media://m1"}},
	}
	if !hasMediaRefs(withRef) {
		t.Fatal("url 上的引用应被识别")
	}

	// 克隆必须深拷贝, 否则解析会改到落库的版本
	clone := cloneSegments(withRef)
	clone[0].Data["text"] = "changed"
	clone[1].Data["url"] = "http://resolved"
	if withRef[0].Data["text"] != "hi" || withRef[1].Data["url"] != "media://m1" {
		t.Fatalf("clone 不是深拷贝: %+v", withRef)
	}
}

func TestRewriteSegmentMediaFromResolvedHistory(t *testing.T) {
	segs := []Segment{
		{Type: "image", Data: map[string]string{"file": "media01.png", "url": "https://s3/media01.png"}},
	}

	var sources []string
	err := rewriteSegmentMedia(segs, func(src string) (string, error) {
		sources = append(sources, src)
		return "media://m3", nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(sources) != 1 || sources[0] != "https://s3/media01.png" {
		t.Fatalf("file 只有文件名时应退回 url 转存, 实际 %+v", sources)
	}
	if segs[0].Data["file"] != "media://m3" || segs[0].Data["url"] != "" {
		t.Fatalf("应改写成引用并清掉 url: %+v", segs[0])
	}
}

// newMediaTestContext 启动带 S3 配置的测试 app, 预签名只在本地计算
func newMediaTestContext(t *testing.T) *BotContext {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	settings := app.Settings()
	settings.S3.Enabled = true
	settings.S3.Endpoint = "http://127.0.0.1:9000"
	settings.S3.Bucket = "bucket"
	settings.S3.Region = "us-east-1"
	settings.S3.AccessKey = "key"
	settings.S3.Secret = "secret"
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}

	col, err := app.FindCollectionByNameOrId(db.TableQQBots)
	if err != nil {
		t.Fatal(err)
	}
	bot := core.NewRecord(col)
	bot.Set("name", "test")
	bot.Set("app_id", "1")
	bot.Set("app_secret", "secret")
	if err := app.Save(bot); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format("2006-01-02 15:04:05.000Z")
	_, err = app.DB().
		NewQuery(`INSERT INTO ` + db.TableMedia + `
			(id, bot, kind, source, width, height, file, key, last_used, created, updated)
			VALUES ('m1', {:bot}, 'image', 'sha256:abc', 640, 480, 'x.png', 'image-m1', {:now}, {:now}, {:now})`).
		Bind(dbx.Params{"bot": bot.Id, "now": now}).
		Execute()
	if err != nil {
		t.Fatal(err)
	}

	return &BotContext{
		mgr:    &Manager{app: app},
		botID:  bot.Id,
		logger: app.Logger(),
	}
}

func TestPersistInboundWithoutS3(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	c := &BotContext{mgr: &Manager{app: app}, botID: "b1", logger: app.Logger()}

	// 未配置 S3 时应先拒绝, 而不是白下载一遍(127.0.0.1:1 不可达)
	_, err = c.persistInbound(context.Background(), attachmentInfo{
		kind: "image", name: "a.png", url: "http://127.0.0.1:1/x.png",
	})
	if err == nil || !strings.Contains(err.Error(), "未配置 S3") {
		t.Fatalf("应提示未配置 S3, 实际 %v", err)
	}

	// 声明大小超过上限时应直接跳过, 连 S3 检查都不做
	_, err = c.persistInbound(context.Background(), attachmentInfo{
		kind: "video", name: "a.mp4", url: "http://127.0.0.1:1/x.mp4", size: maxMediaSize + 1,
	})
	if err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("超限媒体应直接拒绝, 实际 %v", err)
	}
}

func TestMarkdownFromMediaRef(t *testing.T) {
	c := newMediaTestContext(t)

	segs := []Segment{
		textSegment("看图"),
		{Type: "image", Data: map[string]string{"file": "media://m1"}},
	}
	md, err := c.markdownFromSegments(context.Background(), segs)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(md, "media://") {
		t.Fatalf("引用应换成可访问链接: %s", md)
	}
	if !strings.Contains(md, "![image #640px #480px](http://127.0.0.1:9000/bucket/") {
		t.Fatalf("图片应带媒体记录的宽高并指向 S3: %s", md)
	}
	if !strings.HasPrefix(md, "看图") {
		t.Fatalf("文本应保留在图片之前: %s", md)
	}
}
