package media

import (
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/shynome/go-onebots/db"
	_ "github.com/shynome/go-onebots/db/migrations"
)

// newTestApp 启动带 S3 配置的测试 app
// 预签名只在本地计算, 不会真的访问 S3
func newTestApp(t *testing.T) core.App {
	t.Helper()
	return newTestAppWithEndpoint(t, "http://127.0.0.1:9000")
}

func newTestAppWithEndpoint(t *testing.T, endpoint string) core.App {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	settings := app.Settings()
	settings.S3.Enabled = true
	settings.S3.Endpoint = endpoint
	settings.S3.Bucket = "bucket"
	settings.S3.Region = "us-east-1"
	settings.S3.AccessKey = "key"
	settings.S3.Secret = "secret"
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	return app
}

// insertMedia 直接写一行中转媒体, 绕开文件上传(PocketBase 保存文件需要真的 S3)
func insertMedia(t *testing.T, app core.App, botID, id, kind, source string) {
	t.Helper()
	now := time.Now().UTC().Format(dateLayout)
	_, err := app.DB().
		NewQuery(`INSERT INTO ` + db.TableMedia + `
			(id, bot, kind, source, width, height, file, key, last_used, created, updated)
			VALUES ({:id}, {:bot}, {:kind}, {:source}, 640, 480, 'x.png', {:key}, {:now}, {:now}, {:now})`).
		Bind(dbx.Params{
			"id": id, "bot": botID, "kind": kind, "source": source,
			"key": kind + "-" + id, "now": now,
		}).
		Execute()
	if err != nil {
		t.Fatal(err)
	}
}

func newBot(t *testing.T, app core.App) string {
	t.Helper()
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
	return bot.Id
}

func TestResolve(t *testing.T) {
	app := newTestApp(t)
	botID := newBot(t, app)
	insertMedia(t, app, botID, "m1", "image", "sha256:abc")

	store := New(app)
	m, err := store.Resolve("m1")
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "m1" || m.Width != 640 || m.Height != 480 || m.Name != "x.png" {
		t.Fatalf("解析结果不对: %+v", m)
	}
	// PB 在 S3 里的对象 key 是 {collectionId}/{recordId}/{filename}
	if !strings.Contains(m.URL, "/m1/x.png") || !strings.Contains(m.URL, "bucket") {
		t.Fatalf("应生成指向该对象的预签名链接: %s", m.URL)
	}

	if _, err := store.Resolve("nope"); err == nil {
		t.Fatal("不存在的记录应返回错误")
	}
}

func TestMediaFileMaxSize(t *testing.T) {
	app := newTestApp(t)
	col, err := app.FindCollectionByNameOrId(db.TableMedia)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := col.Fields.GetByName("file").(*core.FileField)
	if !ok {
		t.Fatal("onebot_media.file 应为文件字段")
	}
	// FileField 不显式设置时 PB 只允许 5MB, 迁移必须按 MediaMaxSize 写入
	if f.MaxSize != db.MediaMaxSize {
		t.Fatalf("file.MaxSize = %d, 期望 %d", f.MaxSize, db.MediaMaxSize)
	}
}

func TestResolveUsesPublicEndpoint(t *testing.T) {
	app := newTestAppWithEndpoint(t, "http://oss-cn-hangzhou-internal.aliyuncs.com")
	botID := newBot(t, app)
	insertMedia(t, app, botID, "m1", "image", "sha256:abc")

	m, err := New(app).Resolve("m1")
	if err != nil {
		t.Fatal(err)
	}
	// 内网 endpoint 签出的链接 QQ 拉不到, 对外链接必须换成公网域名
	if strings.Contains(m.URL, "-internal") {
		t.Fatalf("对外链接应使用公网域名签名: %s", m.URL)
	}
	if !strings.Contains(m.URL, "oss-cn-hangzhou.aliyuncs.com") {
		t.Fatalf("对外链接 host 不对: %s", m.URL)
	}
}

func TestFindBySourceAndKind(t *testing.T) {
	app := newTestApp(t)
	botID := newBot(t, app)
	insertMedia(t, app, botID, "m1", "image", "sha256:abc")

	store := New(app)
	// 同一来源 + 同一个 kind 才命中去重
	if m, ok, err := store.Find(botID, "image", "sha256:abc"); err != nil || !ok || m.ID != "m1" {
		t.Fatalf("应按来源命中: %+v ok=%v err=%v", m, ok, err)
	}
	if _, ok, _ := store.Find(botID, "video", "sha256:abc"); ok {
		t.Fatal("kind 不同不应命中, 否则图片与视频会互相串用")
	}
	if _, ok, _ := store.Find(botID, "image", ""); ok {
		t.Fatal("空来源不应命中")
	}
}
