// Package feijipan 是小飞机网盘（feijipan.com）PC 网页端的 Go SDK。
//
// 请求行为尽量贴近官方 PC 网页端：query 拦截器插入序与 axios 编码、
// 每个 POST 前的 CORS 预检、header 全表、登录启动链并行爆发、
// 操作后刷新、COS 分片上传等。详见 README 的风控注意事项：
// 单 session 单模拟环境、code=-2 立即停、少登录、克制频率。
package feijipan

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	defaultBaseURL    = "https://api.feijipan.com"
	defaultDevModel   = "chrome"
	defaultDevVersion = "158" // 身份单一配置源：UA/sec-ch-ua/devVersion 同源
	origin            = "https://www.feijipan.com"
)

// 错误哨兵。APIError 携带服务端 code/msg；命中锁定语义时同时包装 ErrLocked。
var (
	// ErrLocked 表示 code=-2 或锁定文案：会话失效/账号被锁。
	// 命中后 SDK 清本地 token 并返回此错误，调用方必须立即停、
	// 不自动重登、不重试，避免加重账号风险。
	ErrLocked = errors.New("feijipan: 会话失效或账号已被锁定，立即停机不要重试/重登")
	// ErrRateLimited 表示搜索等接口的 code/status=-1 限流信号。
	ErrRateLimited = errors.New("feijipan: 操作过于频繁被限流，停手稍后再试")
	// ErrNotLoggedIn 表示本地没有 appToken。
	ErrNotLoggedIn = errors.New("feijipan: 未登录（无 appToken），先 Login")
	// ErrWriteCooldown 表示写操作被可选冷却闸门拦下（未发请求）。
	ErrWriteCooldown = errors.New("feijipan: 写操作冷却中（未发请求）")
)

// APIError 是服务端返回的业务错误（code != 200 或 HTTP 异常）。
type APIError struct {
	HTTPStatus int
	Code       int // 服务端 code；无 JSON 时为 0
	Msg        string
}

func (e *APIError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("feijipan: HTTP %d code=%d msg=%q", e.HTTPStatus, e.Code, e.Msg)
	}
	return fmt.Sprintf("feijipan: HTTP %d msg=%q", e.HTTPStatus, e.Msg)
}

// DebugEvent 是逐请求调试信息（不含 query 值/header 值/body/token）。
type DebugEvent struct {
	Method     string
	Host       string
	Path       string
	Status     int // 0 表示传输错误
	Elapsed    time.Duration
	RemoteAddr string
	Reused     bool
	TLS        string // 如 TLS1.3/TLS_AES_128_GCM_SHA256/alpn="http/1.1"，明文为 plain
	Server     string
	EagleID    string
	Err        error
}

// Session 是可持久化的登录态。UUID 必须固定复用（官方存 localStorage
// 永不轮换）；AppToken 与 UUID/devVersion 绑定同一模拟环境，
// 不要把同一 token 拿到别的 devType/客户端形态里用，有整号锁定风险。
type Session struct {
	UUID       string    `json:"uuid"`
	DevModel   string    `json:"devModel"`
	DevVersion string    `json:"devVersion"`
	AppToken   string    `json:"appToken,omitempty"`
	UserID     int64     `json:"userId,omitempty"`
	Account    int64     `json:"account,omitempty"`
	LoginAt    time.Time `json:"loginAt,omitempty"`
}

// Client 是飞机盘 PC 端客户端。并发安全；但请克制频率，
// 不要多 goroutine 轰炸同一账号。
type Client struct {
	base       string
	http       *http.Client
	cosHTTP    *http.Client
	vodBase    string
	debugHook  func(DebugEvent)
	refresh    bool
	gapMin     time.Duration
	gapMax     time.Duration
	cooldown   time.Duration
	uploadWait time.Duration

	mu   sync.Mutex
	sess Session
}

// Option 配置 Client。
type Option func(*Client)

// WithUUID 固定设备 uuid（强烈建议持久化后每次传入；不传则随机生成）。
func WithUUID(uuid string) Option { return func(c *Client) { c.sess.UUID = uuid } }

// WithDevVersion 设置浏览器大版本（UA/sec-ch-ua/devVersion 三处同源），默认 158。
func WithDevVersion(v string) Option { return func(c *Client) { c.sess.DevVersion = v } }

// WithDevModel 设置 devModel，默认 chrome。
func WithDevModel(m string) Option { return func(c *Client) { c.sess.DevModel = m } }

// WithBaseURL 覆盖 API 基址（测试用）。
func WithBaseURL(u string) Option { return func(c *Client) { c.base = u } }

// WithVODBaseURL 覆盖 COS 上传基址（测试用）。
func WithVODBaseURL(u string) Option { return func(c *Client) { c.vodBase = u } }

// WithHTTPClient 自定义 HTTP client（代理、TLS 等）。
// 注意 SDK 会强制 CheckRedirect 不跟随（下载直链需要拿到 Location）。
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		c.http = h
		c.cosHTTP = h
	}
}

// WithDebugHook 注册逐请求调试回调。
func WithDebugHook(fn func(DebugEvent)) Option { return func(c *Client) { c.debugHook = fn } }

// WithRefresh 控制操作后是否按官方行为刷新列表/容量，默认开。
// 关掉少发请求，但行为与官方网页端不一致。
func WithRefresh(on bool) Option { return func(c *Client) { c.refresh = on } }

// WithRequestGap 设置顺序请求之间的随机间隔区间，默认 200–600ms。
// 传 (0,0) 关闭（测试用；生产不建议关）。
func WithRequestGap(min, max time.Duration) Option {
	return func(c *Client) { c.gapMin, c.gapMax = min, max }
}

// WithWriteCooldown 设置登录后写操作冷却，默认 0（不拦）。
// 新账号/刚重置密码的账号建议开 30 分钟，理由见 README。
func WithWriteCooldown(d time.Duration) Option { return func(c *Client) { c.cooldown = d } }

// WithUploadRefreshDelay 设置上传完成刷新前延时，默认 1200ms（官方防抖）。
func WithUploadRefreshDelay(d time.Duration) Option {
	return func(c *Client) { c.uploadWait = d }
}

// New 构造 Client。
func New(opts ...Option) *Client {
	c := &Client{
		base:       defaultBaseURL,
		vodBase:    "https://" + vodSubAppID + ".vodpro-upload.com",
		refresh:    true,
		gapMin:     200 * time.Millisecond,
		gapMax:     600 * time.Millisecond,
		uploadWait: 1200 * time.Millisecond,
		sess: Session{
			UUID:       newUUIDv4(),
			DevModel:   defaultDevModel,
			DevVersion: defaultDevVersion,
		},
	}
	for _, o := range opts {
		o(c)
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 30 * time.Second} // 官方 axios timeout=3e4
	}
	if c.cosHTTP == nil {
		c.cosHTTP = &http.Client{Timeout: 120 * time.Second}
	}
	// 下载直链需要不跟随重定向；复制一份避免改调用方的 client。
	h := *c.http
	h.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	c.http = &h
	return c
}

// Session 返回当前登录态副本，供持久化。
func (c *Client) Session() Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess
}

// Restore 恢复已持久化的登录态（uuid/token/userId/account/loginAt）。
func (c *Client) Restore(s Session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.UUID != "" {
		c.sess.UUID = s.UUID
	}
	if s.DevModel != "" {
		c.sess.DevModel = s.DevModel
	}
	if s.DevVersion != "" {
		c.sess.DevVersion = s.DevVersion
	}
	c.sess.AppToken = s.AppToken
	c.sess.UserID = s.UserID
	c.sess.Account = s.Account
	c.sess.LoginAt = s.LoginAt
}

// LoggedIn 报告本地是否有 appToken（不发请求验证）。
func (c *Client) LoggedIn() bool { return c.Session().AppToken != "" }

func (c *Client) requireToken() error {
	if !c.LoggedIn() {
		return ErrNotLoggedIn
	}
	return nil
}

// requireWriteGate 可选写冷却闸门：默认关；开了则登录后冷却期内拒绝写操作。
func (c *Client) requireWriteGate() error {
	if c.cooldown <= 0 {
		return nil
	}
	s := c.Session()
	if s.LoginAt.IsZero() {
		return fmt.Errorf("%w: 无登录时间记录，先重新 Login 并等满 %s", ErrWriteCooldown, c.cooldown)
	}
	if elapsed := time.Since(s.LoginAt); elapsed < c.cooldown {
		return fmt.Errorf("%w: 距登录 %s，还差 %s", ErrWriteCooldown,
			elapsed.Round(time.Second), (c.cooldown - elapsed).Round(time.Second))
	}
	return nil
}
