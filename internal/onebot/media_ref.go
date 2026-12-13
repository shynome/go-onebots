package onebot

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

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
// 出站消息把引用放在 file 上, 入站消息放在 url 上(OneBot 里 file 是文件名), 两处都认
// OneBot 规范里收消息时 file 是文件名、url 才是可访问地址, 所以替换成链接时优先放 url
func resolveMediaRefs(segs []Segment, resolve func(id string) (media.Media, error)) {
	for i := range segs {
		s := &segs[i]
		if id := mediaRefID(s.Data["file"]); id != "" {
			if m, err := resolve(id); err == nil {
				if m.Name != "" {
					s.Data["file"] = m.Name
				}
				s.Data["url"] = m.URL
			}
			continue
		}
		if id := mediaRefID(s.Data["url"]); id != "" {
			if m, err := resolve(id); err == nil {
				s.Data["url"] = m.URL
			}
		}
	}
}

// hasMediaRefs 段里是否还有 media:// 引用
func hasMediaRefs(segs []Segment) bool {
	for _, s := range segs {
		if mediaRefID(s.Data["file"]) != "" || mediaRefID(s.Data["url"]) != "" {
			return true
		}
	}
	return false
}

// cloneSegments 深拷贝消息段, 用于落库版本与投递版本共用
func cloneSegments(segs []Segment) []Segment {
	if len(segs) == 0 {
		return nil
	}
	out := make([]Segment, len(segs))
	for i, s := range segs {
		data := make(map[string]string, len(s.Data))
		for k, v := range s.Data {
			data[k] = v
		}
		out[i] = Segment{Type: s.Type, Data: data}
	}
	return out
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
	if err := store.Verify(ctx, m.ID); err != nil {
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
	if err := store.Verify(ctx, m.ID); err != nil {
		return "", err
	}
	return mediaRef(m.ID), nil
}

// inboundMirrorBudget 单条入站消息转存媒体的总预算
// 超时或失败就退回 QQ 原链接, 不能让转存拖住事件投递
const inboundMirrorBudget = 120 * time.Second

// inboundMirrorWorkers 单条消息里并发转存的附件数上限
const inboundMirrorWorkers = 4

// persistInbound 把 QQ 下发的入站媒体转存到 onebot_media
// QQ 的下载链接带 rkey 且短期失效(实测 2 小时左右), 只有转存后才能长期引用;
// 来源固定按内容 sha256 去重, 因为同一张图每次的 URL 都会变
func (c *BotContext) persistInbound(ctx context.Context, info attachmentInfo) (string, error) {
	if info.url == "" {
		return "", fmt.Errorf("入站媒体缺少可下载链接")
	}
	// 先用 QQ 声明的大小挡掉大文件, 不浪费带宽
	if info.size > maxMediaSize {
		return "", fmt.Errorf("媒体 %d MB 超过 %d MB 上限, 不下载", info.size>>20, maxMediaSize>>20)
	}
	if c.mgr == nil || c.mgr.app == nil {
		return "", fmt.Errorf("缺少应用上下文")
	}

	store := media.New(c.mgr.app)
	if !store.Enabled() {
		return "", fmt.Errorf("未配置 S3, 无法转存入站媒体")
	}

	// 流式落临时文件: 大视频不占内存
	path, _, sum, err := c.downloadToTemp(ctx, info.url)
	if err != nil {
		return "", err
	}
	defer os.Remove(path)

	source := "sha256:" + sum
	if m, ok, ferr := store.Find(c.botID, info.kind, source); ferr == nil && ok {
		return mediaRef(m.ID), nil
	}

	w, h := 0, 0
	if info.kind == "image" {
		w, h = imageSizeFile(path)
	}
	name := "media" + extensionOfFile(path)
	m, err := store.SaveLocal(c.botID, info.kind, source, path, name, w, h)
	if err != nil {
		return "", err
	}
	return mediaRef(m.ID), nil
}

// downloadToTemp 流式下载到临时文件, 返回路径、大小与内容 sha256
// 超过 maxMediaSize 立即中断并清理
func (c *BotContext) downloadToTemp(ctx context.Context, rawURL string) (string, int64, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, "", fmt.Errorf("下载媒体失败: HTTP %d", resp.StatusCode)
	}

	f, err := os.CreateTemp("", "onebot-media-*")
	if err != nil {
		return "", 0, "", err
	}
	path := f.Name()

	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(resp.Body, maxMediaSize+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxMediaSize {
		err = fmt.Errorf("媒体超过 %d MB 上限", maxMediaSize>>20)
	}
	if err != nil {
		os.Remove(path)
		return "", 0, "", err
	}
	return path, n, hex.EncodeToString(hash.Sum(nil)), nil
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
