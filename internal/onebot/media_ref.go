package onebot

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"

	"github.com/shynome/go-onebots/internal/media"
)

// mediaRefPrefix 中转媒体引用前缀
// 出站队列与事件日志里只存 media://<记录 id>, 用到时再换成预签名链接,
// 避免 base64 在 DB 里再存一份
const mediaRefPrefix = "media://"

func mediaRef(id string) string {
	return mediaRefPrefix + id
}

// mediaRefID 取出引用里的记录 id, 不是引用时返回空串
func mediaRefID(s string) string {
	if !strings.HasPrefix(s, mediaRefPrefix) {
		return ""
	}
	return strings.TrimPrefix(s, mediaRefPrefix)
}

func isRemoteURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// isMediaSource 判断 file 是否自带可解析的媒体数据
// 历史消息里的 file 是文件名, 只有 url 能真正取到内容
func isMediaSource(s string) bool {
	return isRemoteURL(s) ||
		strings.HasPrefix(s, "base64://") ||
		strings.HasPrefix(s, "file://") ||
		strings.HasPrefix(s, "/")
}

// prepareOutbound 把消息里的媒体先转存到 onebot_media
// 段内只留 media:// 引用, base64 不再写进 onebot_outbox / onebot_events
func (c *BotContext) prepareOutbound(ctx context.Context, ob *outbound) error {
	if err := rewriteSegmentMedia(ob.segments, func(src string) (string, error) {
		return c.persistImage(ctx, src)
	}); err != nil {
		return err
	}

	if m := ob.media; m != nil && m.url == "" && m.file != "" && mediaRefID(m.file) == "" {
		ref, err := c.persistMedia(ctx, m.kind, m.file)
		if err != nil {
			return err
		}
		// 公网 URL 无需转存, 保留原值直接透传
		if ref != "" {
			m.file = ref
		}
	}
	return nil
}

// rewriteSegmentMedia 把图片段里的媒体来源换成中转媒体引用
func rewriteSegmentMedia(segs []Segment, persist func(src string) (string, error)) error {
	for i := range segs {
		s := &segs[i]
		if s.Type != "image" {
			continue
		}
		src := s.Data["file"]
		if mediaRefID(src) != "" {
			continue
		}
		// 历史消息段原样回发时 file 只是文件名, 退回 url 取数据
		if !isMediaSource(src) && isRemoteURL(s.Data["url"]) {
			src = s.Data["url"]
		}
		if src == "" {
			continue
		}
		ref, err := persist(src)
		if err != nil {
			return err
		}
		s.Data["file"] = ref
		delete(s.Data, "url")
	}
	return nil
}

// resolveMediaRefs 把段里的 media:// 引用换成可访问链接
// OneBot 规范里收消息时 file 是文件名、url 才是可访问地址, 所以两个字段都填
func resolveMediaRefs(segs []Segment, resolve func(id string) (media.Media, error)) {
	for i := range segs {
		s := &segs[i]
		id := mediaRefID(s.Data["file"])
		if id == "" {
			continue
		}
		m, err := resolve(id)
		if err != nil {
			continue
		}
		if m.Name != "" {
			s.Data["file"] = m.Name
		}
		s.Data["url"] = m.URL
	}
}

// persistImage 把图片转存到 onebot_media 并返回引用, 同一来源只存一份
func (c *BotContext) persistImage(ctx context.Context, file string) (string, error) {
	store := media.New(c.mgr.app)

	// 公网链接可以只凭 URL 判断缓存, 连下载都不需要
	if isRemoteURL(file) && !needMirror(file) {
		if m, ok, err := store.Find(c.botID, "image", "url:"+file); err == nil && ok {
			return mediaRef(m.ID), nil
		}
	}

	data, err := c.loadMediaData(ctx, file)
	if err != nil {
		return "", err
	}

	source := mediaSource(file, data)
	if m, ok, ferr := store.Find(c.botID, "image", source); ferr == nil && ok {
		return mediaRef(m.ID), nil
	}

	w, h := imageSize(data)
	m, err := store.SaveMedia(c.botID, "image", source, "media"+extensionOf(data), data, w, h)
	if err != nil {
		return "", err
	}
	if err := verifyMediaURL(ctx, m.URL); err != nil {
		return "", err
	}
	return mediaRef(m.ID), nil
}

// persistMedia 把语音/视频/文件等富媒体转存到 onebot_media 并返回引用
// 公网 URL 无需转存, 返回空串表示保留原值直接透传
func (c *BotContext) persistMedia(ctx context.Context, kind, file string) (string, error) {
	if isRemoteURL(file) && !needMirror(file) {
		return "", nil
	}

	data, err := c.loadMediaData(ctx, file)
	if err != nil {
		return "", err
	}

	store := media.New(c.mgr.app)
	source := mediaSource(file, data)
	if m, ok, ferr := store.Find(c.botID, kind, source); ferr == nil && ok {
		return mediaRef(m.ID), nil
	}

	// 富媒体里也可能夹带图片, 顺手解析尺寸, 供 markdown 路径复用同一条记录
	w, h := 0, 0
	if kind == "image" {
		w, h = imageSize(data)
	}
	m, err := store.SaveMedia(c.botID, kind, source, "media"+extensionOf(data), data, w, h)
	if err != nil {
		return "", err
	}
	if err := verifyMediaURL(ctx, m.URL); err != nil {
		return "", err
	}
	return mediaRef(m.ID), nil
}

// loadMediaData 读取媒体原始数据
// 支持公网/内网 URL、base64:// 与 file:// 本机路径
func (c *BotContext) loadMediaData(ctx context.Context, file string) ([]byte, error) {
	switch {
	case isRemoteURL(file):
		data, err := c.downloadBytes(ctx, file)
		if err != nil {
			return nil, fmt.Errorf("媒体需要服务端本身能访问: %w", err)
		}
		return data, nil
	case strings.HasPrefix(file, "base64://"):
		data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(file, "base64://"))
		if err != nil {
			return nil, fmt.Errorf("base64 解码失败: %w", err)
		}
		return data, nil
	default:
		data, err := os.ReadFile(strings.TrimPrefix(file, "file://"))
		if err != nil {
			return nil, fmt.Errorf("读取本地媒体失败(仅支持服务本机路径): %w", err)
		}
		return data, nil
	}
}
