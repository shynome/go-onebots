package qqbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avast/retry-go/v5"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type GatewayInfo struct {
	URL string `json:"url"`
}

// Gateway 获取 ws 网关地址
func (c *Client) Gateway(ctx context.Context) (GatewayInfo, error) {
	var info GatewayInfo
	if err := c.Call(ctx, http.MethodGet, "/gateway", nil, &info); err != nil {
		return GatewayInfo{}, err
	}
	if info.URL == "" {
		return GatewayInfo{}, errors.New("网关地址为空")
	}
	return info, nil
}

const (
	wsWriteTimeout   = 10 * time.Second
	defaultHeartbeat = 30 * time.Second
	// hbAckTimeoutTicks 连续多少个心跳周期收不到 ACK 就认为连接已假死
	hbAckTimeoutTicks = 2
	// shortConnThreshold 连接存活短于该值视为异常, 重连前稍作退避
	shortConnThreshold = time.Minute
	shortConnBackoff   = 5 * time.Second
)

// reconnectRequest 服务端(op 7)要求重连: 立即重连并 resume
// lived 是本次连接的存活时长, 用来识别服务端异常地频繁踢连接
type reconnectRequest struct {
	lived time.Duration
}

func (e *reconnectRequest) Error() string { return "服务端要求重新连接" }

// fatalError 不可恢复的错误(分片/intent 配置错误、机器人被封禁等), 重连没有意义
type fatalError struct{ err error }

func (e *fatalError) Error() string { return e.err.Error() }
func (e *fatalError) Unwrap() error { return e.err }

func fatal(format string, args ...any) error {
	return &fatalError{err: fmt.Errorf(format, args...)}
}

// Events 建立网关连接并持续推送事件, 内部负责心跳与断线重连(resume)
// 返回的 channel 在 ctx 结束后关闭
func (c *Client) Events(ctx context.Context, intents Intent) <-chan Payload {
	out := make(chan Payload, 64)
	go func() {
		defer close(out)

		retrier := retry.New(
			retry.Context(ctx),
			retry.Attempts(0),
			// 普通错误指数退避, 单次最多 30s; 服务端要求重连则尽快重连
			retry.MaxDelay(30*time.Second),
			retry.DelayType(func(n uint, err error, cfg retry.DelayContext) time.Duration {
				var rr *reconnectRequest
				if errors.As(err, &rr) {
					if rr.lived < shortConnThreshold {
						// 刚连上就被踢, 大概率是异常, 退避一下避免打爆网关
						return shortConnBackoff
					}
					return 0
				}
				return retry.CombineDelay(retry.BackOffDelay, retry.RandomDelay)(n, err, cfg)
			}),
			// 不可恢复的错误不再重试
			retry.RetryIf(func(err error) bool {
				var fe *fatalError
				return !errors.As(err, &fe)
			}),
			retry.OnRetry(func(n uint, err error) {
				if ctx.Err() != nil {
					// 主动关闭时不算异常退出, 不打重连日志
					return
				}
				var rr *reconnectRequest
				if errors.As(err, &rr) {
					// op 7 是服务端的正常轮换/负载调度, 保留 warn 但带上足够上下文
					session, seq := c.session()
					c.logger().Warn("qq 网关连接结束, 准备重连",
						"reason", rr.Error(),
						"lived", rr.lived.Round(time.Second),
						"session", session,
						"seq", seq,
						"attempt", n+1,
					)
					return
				}
				c.logger().Warn("qq 网关连接结束, 准备重连", "error", err, "attempt", n+1)
			}),
		)
		if err := retrier.Do(func() error {
			return c.runOnce(ctx, intents, out)
		}); err != nil && ctx.Err() == nil {
			// 走到这里说明命中不可恢复错误, 事件循环到此结束
			c.logger().Error("qq 网关已停止重连", "error", err)
		}
	}()
	return out
}

func (c *Client) runOnce(ctx context.Context, intents Intent, out chan<- Payload) (err error) {
	start := time.Now()
	info, err := c.Gateway(ctx)
	if err != nil {
		return fmt.Errorf("获取网关地址失败: %w", err)
	}

	conn, _, err := websocket.Dial(ctx, info.URL, nil)
	if err != nil {
		return fmt.Errorf("连接网关失败: %w", err)
	}
	defer conn.CloseNow()
	defer func() {
		var ce websocket.CloseError
		if !errors.As(err, &ce) {
			return
		}
		switch ce.Code {
		case 4006, 4007:
			// 会话失效 / seq 错误, 无法 resume, 下次必须重新 identify
			c.ClearSession()
		case 4009:
			// 连接过期, 保留会话, 下次走 resume(官方文档要求)
		case 4010, 4011, 4012, 4013, 4014, 4914, 4915:
			// 分片/intent/版本/机器人状态错误, 重连解决不了, 交给上层停止
			err = fatal("网关关闭(code=%d reason=%q): %w", ce.Code, ce.Reason, err)
		}
	}()

	// op 10 hello
	helloCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	var hello Payload
	err = wsjson.Read(helloCtx, conn, &hello)
	cancel()
	if err != nil {
		return fmt.Errorf("读取 hello 失败: %w", err)
	}
	if hello.Op != OpHello {
		return fmt.Errorf("期望 op=%d hello, 实际 op=%d", OpHello, hello.Op)
	}
	var helloData struct {
		HeartbeatInterval int `json:"heartbeat_interval"`
	}
	if err := json.Unmarshal(hello.Data, &helloData); err != nil {
		return fmt.Errorf("解析 hello 失败: %w", err)
	}
	interval := time.Duration(helloData.HeartbeatInterval) * time.Millisecond
	if interval <= 0 {
		interval = defaultHeartbeat
	}

	// ws 写操作不是并发安全的, 统一串行化
	var writeMu sync.Mutex
	write := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
		defer cancel()
		return wsjson.Write(wctx, conn, v)
	}

	token, err := c.AccessToken(ctx)
	if err != nil {
		return fmt.Errorf("获取 token 失败: %w", err)
	}
	authToken := "QQBot " + token

	sessionID, seq := c.session()
	if sessionID == "" {
		c.logger().Info("qq 网关 identify", "intents", intents)
		if err := write(map[string]any{
			"op": OpIdentify,
			"d": map[string]any{
				"token":   authToken,
				"intents": intents,
				"shard":   []int{0, 1},
				"properties": map[string]string{
					"$os":      "linux",
					"$browser": "go-onebots",
					"$device":  "go-onebots",
				},
			},
		}); err != nil {
			return fmt.Errorf("发送 identify 失败: %w", err)
		}
	} else {
		if seq > 5 {
			seq -= 5 // 多重放几条, 避免边界丢消息
		} else {
			seq = 0
		}
		c.logger().Info("qq 网关 resume", "session", sessionID, "seq", seq)
		if err := write(map[string]any{
			"op": OpResume,
			"d": map[string]any{
				"token":      authToken,
				"session_id": sessionID,
				"seq":        seq,
			},
		}); err != nil {
			return fmt.Errorf("发送 resume 失败: %w", err)
		}
	}

	// 心跳 + ACK 监控: 连续多个周期没收到 op 11 说明连接已假死, 主动断开重连
	var lastAck atomic.Int64
	lastAck.Store(time.Now().UnixNano())
	hbCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if time.Since(time.Unix(0, lastAck.Load())) > hbAckTimeoutTicks*interval {
					c.logger().Warn("qq 网关心跳无响应, 主动重连", "timeout", hbAckTimeoutTicks*interval)
					_ = conn.CloseNow()
					return
				}
				_, seq := c.session()
				var d any
				if seq > 0 {
					d = seq
				}
				if err := write(map[string]any{"op": OpHeartbeat, "d": d}); err != nil {
					// 写失败时读循环未必会自己返回, 直接关掉连接解除阻塞
					_ = conn.CloseNow()
					return
				}
			}
		}
	}()

	// 读循环
	for {
		var p Payload
		if err := wsjson.Read(ctx, conn, &p); err != nil {
			return fmt.Errorf("读取网关消息失败: %w", err)
		}
		switch p.Op {
		case OpDispatch:
			c.saveSeq(p.Seq)
			if p.Event == EventReady {
				var ready ReadyData
				if err := json.Unmarshal(p.Data, &ready); err == nil && ready.SessionID != "" {
					c.saveSession(ready.SessionID)
					c.logger().Info("qq 网关就绪", "bot", ready.User.Username, "openid", ready.User.ID)
				}
			}
			select {
			case out <- p:
			case <-ctx.Done():
				return ctx.Err()
			}
		case OpReconnect:
			return &reconnectRequest{lived: time.Since(start)}
		case OpInvalid:
			c.ClearSession()
			return errors.New("identify/resume 参数有误, 已清除会话")
		case OpHeartbeatACK:
			lastAck.Store(time.Now().UnixNano())
		}
	}
}
