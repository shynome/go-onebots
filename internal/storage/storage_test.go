package storage

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/tests"
)

func TestPublicEndpoint(t *testing.T) {
	cases := map[string]string{
		"http://oss-cn-hangzhou-internal.aliyuncs.com":       "http://oss-cn-hangzhou.aliyuncs.com",
		"https://oss-cn-hangzhou-internal.aliyuncs.com":      "https://oss-cn-hangzhou.aliyuncs.com",
		"https://oss-cn-hangzhou-internal.aliyuncs.com:9000": "https://oss-cn-hangzhou.aliyuncs.com:9000",
		"https://bkt.oss-cn-hangzhou-internal.aliyuncs.com":  "https://bkt.oss-cn-hangzhou.aliyuncs.com",
		"https://oss-cn-hangzhou.aliyuncs.com":               "https://oss-cn-hangzhou.aliyuncs.com",
		"http://127.0.0.1:9000":                              "http://127.0.0.1:9000",
		"https://minio.internal.example.com":                 "https://minio.internal.example.com",
		"oss-cn-hangzhou-internal.aliyuncs.com":              "oss-cn-hangzhou.aliyuncs.com",
	}
	for in, want := range cases {
		if got := PublicEndpoint(in); got != want {
			t.Errorf("PublicEndpoint(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

func TestPresignUsesPublicEndpoint(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	settings := app.Settings()
	settings.S3.Enabled = true
	settings.S3.Endpoint = "http://oss-cn-hangzhou-internal.aliyuncs.com"
	settings.S3.Bucket = "bucket"
	settings.S3.Region = "cn-hangzhou"
	settings.S3.AccessKey = "key"
	settings.S3.Secret = "secret"
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}

	s3, err := New(app)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	pub, err := s3.PresignGet(ctx, "col/rec/x.png", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := s3.PresignGetInternal(ctx, "col/rec/x.png", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(pub, "-internal") {
		t.Fatalf("对外链接必须用公网域名签名: %s", pub)
	}
	if !strings.Contains(internal, "-internal") {
		t.Fatalf("自检链接应走内网域名: %s", internal)
	}

	u, err := url.Parse(pub)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u.Hostname(), ".aliyuncs.com") {
		t.Fatalf("公网 host 不对: %s", u.Host)
	}
}
