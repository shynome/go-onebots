// Package storage 封装 PocketBase 配置的 S3, 用于富媒体中转
package storage

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/pocketbase/pocketbase/core"
)

// maxPresignExpiry S3 SigV4 预签名 URL 的最大有效期
const maxPresignExpiry = 7 * 24 * time.Hour

type S3 struct {
	cli     *minio.Client
	presign *minio.Client
	bucket  string
}

// New 从 PocketBase 的 S3 设置构造客户端, 未启用时返回错误
// cli 用设置里的 endpoint(通常是内网, 上传/列举走它);
// presign 在内网 endpoint 可推导出公网域名时改用公网域名, 否则与 cli 相同。
// QQ 只能拉公网链接, 而预签名把 host 一起签进去, 所以签名必须用公网 endpoint。
func New(app core.App) (*S3, error) {
	cfg := app.Settings().S3
	if !cfg.Enabled {
		return nil, fmt.Errorf("PocketBase 未启用 S3 存储")
	}
	if cfg.Bucket == "" || cfg.AccessKey == "" || cfg.Secret == "" {
		return nil, fmt.Errorf("S3 配置不完整")
	}

	cli, err := newClient(cfg, cfg.Endpoint)
	if err != nil {
		return nil, err
	}

	presign := cli
	if pub := PublicEndpoint(cfg.Endpoint); pub != cfg.Endpoint {
		if presign, err = newClient(cfg, pub); err != nil {
			return nil, fmt.Errorf("初始化公网 S3 客户端失败: %w", err)
		}
	}
	return &S3{cli: cli, presign: presign, bucket: cfg.Bucket}, nil
}

func newClient(cfg core.S3Config, endpoint string) (*minio.Client, error) {
	secure := true
	if strings.HasPrefix(endpoint, "http://") {
		endpoint = strings.TrimPrefix(endpoint, "http://")
		secure = false
	}
	endpoint = strings.TrimPrefix(endpoint, "https://")

	lookup := minio.BucketLookupAuto
	if cfg.ForcePathStyle {
		lookup = minio.BucketLookupPath
	}

	cli, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.Secret, ""),
		Secure:       secure,
		Region:       cfg.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化 S3 客户端失败: %w", err)
	}
	return cli, nil
}

// PublicEndpoint 从内网 endpoint 推导出公网 endpoint
// 阿里云 OSS 的内网域名形如 oss-cn-hangzhou-internal.aliyuncs.com,
// 去掉 -internal 就是同一 bucket 的公网域名; 其它 provider 原样返回
func PublicEndpoint(raw string) string {
	if !strings.Contains(raw, "-internal") {
		return raw
	}
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		u.Host = strings.Replace(u.Host, "-internal", "", 1)
		return u.String()
	}
	// 没写 scheme 时 url.Parse 解析不出 host, 退化成直接替换
	return strings.Replace(raw, "-internal", "", 1)
}

// PresignGet 生成给外部(QQ)下载的链接, 走公网 endpoint 的签名
// 超过 7 天会被截断(SigV4 限制)
func (s *S3) PresignGet(ctx context.Context, key string, expiry time.Duration) (string, error) {
	return presign(s.presign, s.bucket, key, expiry)
}

// PresignGetInternal 生成只给服务端自检用的链接, 走设置里的(内网) endpoint
// 公网域名不一定从服务器所在网络可达, 自检用它才不会误报
func (s *S3) PresignGetInternal(ctx context.Context, key string, expiry time.Duration) (string, error) {
	return presign(s.cli, s.bucket, key, expiry)
}

func presign(cli *minio.Client, bucket, key string, expiry time.Duration) (string, error) {
	if expiry <= 0 || expiry > maxPresignExpiry {
		expiry = maxPresignExpiry
	}
	u, err := cli.PresignedGetObject(context.Background(), bucket, key, expiry, nil)
	if err != nil {
		return "", fmt.Errorf("生成预签名链接失败: %w", err)
	}
	return u.String(), nil
}

// List 列出前缀下的对象 key, 用于诊断
func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	for obj := range s.cli.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			return keys, obj.Err
		}
		keys = append(keys, obj.Key)
	}
	return keys, nil
}
