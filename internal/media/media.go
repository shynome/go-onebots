// Package media 管理中转富媒体: 通过 PocketBase 的 file 字段存储, 由 PB 负责 S3 生命周期
package media

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"
	"github.com/shynome/go-onebots/db"
	"github.com/shynome/go-onebots/internal/storage"
)

const (
	// dateLayout PocketBase 存库用的时间格式
	dateLayout = "2006-01-02 15:04:05.000Z"
	// touchInterval 命中缓存刷新 last_used 的最小间隔
	// 热点图片每条消息都会被引用, 一小时一次足够精确, 又不至于频繁写库
	touchInterval = time.Hour
)

type Store struct {
	app    core.App
	s3     *storage.S3
	expiry time.Duration
}

func New(app core.App) *Store {
	s3, err := storage.New(app)
	if err != nil {
		app.Logger().Warn("S3 不可用, 将不支持中转媒体(本地文件 / base64 / 内网 URL)", "reason", err)
		s3 = nil
	}

	expiry := 7 * 24 * time.Hour
	if days := app.Settings().Logs.MaxDays; days > 0 {
		if d := time.Duration(days) * 24 * time.Hour; d < expiry {
			expiry = d
		}
	}
	if expiry < time.Hour {
		expiry = time.Hour
	}

	return &Store{app: app, s3: s3, expiry: expiry}
}

// Enabled 是否配置了可用的 S3
// 入站媒体转存前先判断, 避免白下载一遍才发现存不进去
func (s *Store) Enabled() bool {
	return s.s3 != nil
}

// SavePath 保存本地文件
func (s *Store) SavePath(botID, kind, localPath string) (Media, error) {
	f, err := filesystem.NewFileFromPath(localPath)
	if err != nil {
		return Media{}, fmt.Errorf("读取本地文件失败: %w", err)
	}
	return s.saveMedia(botID, kind, f, nil)
}

// SaveLocal 保存本地临时文件并记录来源与尺寸
// 入站媒体先落临时文件(避免大文件进内存), 再走这里转存;
// filename 用来修正临时文件名, 否则 PocketBase 会按随机名判断 MIME
func (s *Store) SaveLocal(botID, kind, source, localPath, filename string, w, h int) (Media, error) {
	f, err := filesystem.NewFileFromPath(localPath)
	if err != nil {
		return Media{}, fmt.Errorf("读取本地文件失败: %w", err)
	}
	if filename != "" {
		f.Name = filename
		f.OriginalName = filename
	}
	return s.saveMedia(botID, kind, f, map[string]any{
		"source": source,
		"width":  w,
		"height": h,
	})
}

// SaveBytes 保存内存数据
func (s *Store) SaveBytes(botID, kind, filename string, data []byte) (Media, error) {
	f, err := filesystem.NewFileFromBytes(data, filename)
	if err != nil {
		return Media{}, fmt.Errorf("构造文件失败: %w", err)
	}
	return s.saveMedia(botID, kind, f, nil)
}

// Media 已中转的媒体: 记录 id、可访问 URL 与原始文件名
// 发送队列与事件日志里只存 id, 用到时再用 Resolve 换新的预签名链接
type Media struct {
	ID     string
	URL    string
	Name   string // 落库时的文件名, OneBot 消息段的 file 字段用它
	Width  int
	Height int
}

// Find 按来源查已中转的媒体, 用于跨消息去重
// 同一个来源只会下载/转存一次; kind 参与匹配, 避免同内容的图片与语音/文件互相串用
func (s *Store) Find(botID, kind, source string) (Media, bool, error) {
	if source == "" {
		return Media{}, false, nil
	}
	recs, err := s.app.FindRecordsByFilter(db.TableMedia,
		"bot = {:bot} && kind = {:kind} && source = {:source}", "-created", 1, 0,
		dbx.Params{"bot": botID, "kind": kind, "source": source},
	)
	if err != nil {
		return Media{}, false, err
	}
	if len(recs) == 0 {
		return Media{}, false, nil
	}
	// 命中即视为一次使用, 刷新后清理不会把它当过期媒体删掉
	s.touch(recs[0])
	m, err := s.toMedia(recs[0])
	if err != nil {
		return Media{}, false, err
	}
	return m, true, nil
}

// SaveMedia 保存媒体并记录来源与尺寸(图片), 便于后续按来源去重
func (s *Store) SaveMedia(botID, kind, source, filename string, data []byte, w, h int) (Media, error) {
	f, err := filesystem.NewFileFromBytes(data, filename)
	if err != nil {
		return Media{}, fmt.Errorf("构造文件失败: %w", err)
	}
	return s.saveMedia(botID, kind, f, map[string]any{
		"source": source,
		"width":  w,
		"height": h,
	})
}

// Resolve 按记录 id 生成可访问 URL, 命中即刷新 last_used
// 预签名链接有有效期, 每次发送 / 查历史都重新生成
func (s *Store) Resolve(id string) (Media, error) {
	if id == "" {
		return Media{}, fmt.Errorf("缺少中转媒体 id")
	}
	rec, err := s.app.FindRecordById(db.TableMedia, id)
	if err != nil {
		return Media{}, fmt.Errorf("中转媒体不存在: %w", err)
	}
	s.touch(rec)
	return s.toMedia(rec)
}

func (s *Store) toMedia(rec *core.Record) (Media, error) {
	url, err := s.recordURL(rec)
	if err != nil {
		return Media{}, err
	}
	return Media{
		ID:     rec.Id,
		URL:    url,
		Name:   rec.GetString("file"),
		Width:  rec.GetInt("width"),
		Height: rec.GetInt("height"),
	}, nil
}

// objectKey PocketBase 在 S3 中的对象 key 就是 {collectionId}/{recordId}/{filename}
func objectKey(rec *core.Record) (string, error) {
	name := rec.GetString("file")
	if name == "" {
		return "", fmt.Errorf("中转文件未保存成功")
	}
	return fmt.Sprintf("%s/%s/%s", rec.Collection().Id, rec.Id, name), nil
}

// Verify 确认中转媒体真的可下载, 否则 QQ 只会返回 40093007
// 自检用内网 endpoint 签出的链接: 对外链接走公网域名, 服务器不一定能访问它
func (s *Store) Verify(ctx context.Context, id string) error {
	if s.s3 == nil {
		return fmt.Errorf("未配置 S3, 无法校验中转媒体")
	}
	rec, err := s.app.FindRecordById(db.TableMedia, id)
	if err != nil {
		return fmt.Errorf("中转媒体不存在: %w", err)
	}
	key, err := objectKey(rec)
	if err != nil {
		return err
	}
	url, err := s.s3.PresignGetInternal(ctx, key, 5*time.Minute)
	if err != nil {
		return err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes=0-0")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("媒体链接不可访问: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("媒体链接返回 %d: %s", resp.StatusCode, body)
	}
	return nil
}

func (s *Store) saveMedia(botID, kind string, f *filesystem.File, extra map[string]any) (Media, error) {
	if s.s3 == nil {
		return Media{}, fmt.Errorf("未配置 S3, 不支持发送图片等中转媒体; 请改用公网可访问的 URL 或在 PocketBase 设置里配置 S3")
	}

	col, err := s.app.FindCachedCollectionByNameOrId(db.TableMedia)
	if err != nil {
		return Media{}, err
	}

	rec := core.NewRecord(col)
	rec.Set("bot", botID)
	rec.Set("kind", kind)
	// key 是 system 字段且带唯一索引, 保留写入唯一值
	rec.Set("key", fmt.Sprintf("%s-%d", kind, time.Now().UnixNano()))
	rec.Set("last_used", time.Now())
	rec.Set("file", f)
	for k, v := range extra {
		rec.Set(k, v)
	}

	// PB 保存时会写入 S3, 删除记录时自动删除对象
	if err := s.app.Save(rec); err != nil {
		return Media{}, fmt.Errorf("保存中转文件失败: %w", err)
	}
	return s.toMedia(rec)
}

// touch 刷新媒体最近使用时间
// 直接写 SQL, 不走 app.Save, 以免顺带把 updated(最后修改时间) 刷成使用时间
func (s *Store) touch(rec *core.Record) {
	if last := rec.GetDateTime("last_used").Time(); !last.IsZero() && time.Since(last) < touchInterval {
		return
	}
	_, err := s.app.DB().
		NewQuery("UPDATE " + db.TableMedia + " SET last_used = {:now} WHERE id = {:id}").
		Bind(dbx.Params{"now": time.Now().UTC().Format(dateLayout), "id": rec.Id}).
		Execute()
	if err != nil {
		s.app.Logger().Warn("刷新媒体使用时间失败", "error", err, "media", rec.Id)
	}
}

func (s *Store) recordURL(rec *core.Record) (string, error) {
	if s.s3 == nil {
		return "", fmt.Errorf("未配置 S3, 无法生成中转媒体链接")
	}
	key, err := objectKey(rec)
	if err != nil {
		return "", err
	}
	u, err := s.s3.PresignGet(context.Background(), key, s.expiry)
	if err != nil {
		return "", fmt.Errorf("生成 S3 预签名失败: %w", err)
	}
	return u, nil
}

// Cleanup 删除 cutoff 前已不再使用的记录, 关联文件由 PocketBase 自动删除
// 按 last_used 判定: 老图只要还在被引用就会一直续期
func (s *Store) Cleanup(cutoff time.Time, batch int) (int, error) {
	if batch <= 0 {
		batch = 200
	}

	deleted := 0
	for {
		recs, err := s.app.FindRecordsByFilter(db.TableMedia,
			"(last_used < {:cutoff} || last_used = null)", "last_used", batch, 0,
			dbx.Params{"cutoff": cutoff.UTC().Format(dateLayout)},
		)
		if err != nil {
			return deleted, err
		}
		if len(recs) == 0 {
			return deleted, nil
		}
		for _, rec := range recs {
			if err := s.app.Delete(rec); err != nil {
				return deleted, err
			}
			deleted++
		}
	}
}
