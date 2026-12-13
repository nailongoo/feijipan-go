package feijipan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"time"
)

// gap 是顺序请求间随机小间隔（官方多路隐式并行，串行+间隔是刻意折中）。
func (c *Client) gap() {
	if c.gapMax <= 0 {
		return
	}
	d := c.gapMin
	if c.gapMax > c.gapMin {
		d += time.Duration(mathrand.Int63n(int64(c.gapMax - c.gapMin)))
	}
	time.Sleep(d)
}

func (c *Client) userAgent() string {
	return fmt.Sprintf("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36", c.Session().DevVersion)
}

// secChUA 与 devVersion 同源，GREASE 形态与官方网页端一致。
func (c *Client) secChUA() string {
	v := c.Session().DevVersion
	return fmt.Sprintf(`"Not-A.Brand";v="99", "Google Chrome";v="%s", "Chromium";v="%s"`, v, v)
}

type headerKind int

const (
	hdrXHR headerKind = iota // axios XHR
	hdrNav                   // iframe 导航（下载）
)

// applyHeaders 补齐浏览器自动头 + axios 默认头。
// 不发 Authorization/X-Requested-With/Cookie/Priority——与官方网页端一致。
// Accept-Encoding 不手工设置，Go 只报实际能解的 gzip，不谎报 br/zstd。
func (c *Client) applyHeaders(req *http.Request, kind headerKind, hasBody bool) {
	h := req.Header
	h.Set("User-Agent", c.userAgent())
	h.Set("sec-ch-ua", c.secChUA())
	h.Set("sec-ch-ua-mobile", "?0")
	h.Set("sec-ch-ua-platform", `"Windows"`)
	h.Set("Accept-Language", "zh-CN,zh;q=0.9")
	h.Set("Referer", origin+"/") // 深链也恒为根路径，与官方一致
	if kind == hdrNav {
		h.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/jxl,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7")
		h.Set("Sec-Fetch-Dest", "iframe")
		h.Set("Sec-Fetch-Mode", "navigate")
		h.Set("Sec-Fetch-Site", "same-site")
		h.Set("Sec-Fetch-Storage-Access", "active")
		h.Set("Upgrade-Insecure-Requests", "1")
		return
	}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Origin", origin)
	h.Set("Sec-Fetch-Dest", "empty")
	h.Set("Sec-Fetch-Mode", "cors")
	h.Set("Sec-Fetch-Site", "same-site")
	if hasBody {
		h.Set("Content-Type", "application/json") // axios 设定，无 charset
	}
}

// interceptorParams 复刻官方请求拦截器：公共参数插入序 + 业务参数
// （同名覆盖值、位置不变）+ appToken 最后注入。
// devType 写死 "6"(PC)：同 token 跨 devType 使用有整号锁定风险，禁止改。
func (c *Client) interceptorParams(biz params) params {
	s := c.Session()
	q := params{
		p("uuid", s.UUID),
		p("devType", "6"),
		p("devCode", s.UUID),
		p("devModel", s.DevModel),
		p("devVersion", s.DevVersion),
		p("appVersion", ""),
		p("timestamp", encryptHex(strconv.FormatInt(time.Now().UnixMilli(), 10))),
		p("extra", "2"),
	}
	for _, kv := range biz {
		if kv.skip {
			found := false
			for i := range q {
				if q[i].key == kv.key {
					q[i].skip = true
					found = true
				}
			}
			if !found {
				q = append(q, kv)
			}
			continue
		}
		q.set(kv.key, kv.val)
	}
	q.set("appToken", s.AppToken)
	return q
}

// vipWarmupParams 启动预热手工拼参（裸 axios，不走拦截器，无 appVersion）。
func (c *Client) vipWarmupParams() params {
	s := c.Session()
	return params{
		p("extra", "2"),
		p("devType", "6"),
		p("devModel", s.DevModel),
		p("devVersion", s.DevVersion),
		p("appToken", s.AppToken),
		p("timestamp", encryptHex(strconv.FormatInt(time.Now().UnixMilli(), 10))),
		p("uuid", s.UUID),
		p("devCode", s.UUID),
	}
}

type response struct {
	Status int
	Header http.Header
	Raw    []byte
	JSON   map[string]any
	Code   *int
	Msg    string
}

func (r *response) apiError() error {
	code := 0
	if r.Code != nil {
		code = *r.Code
	}
	return &APIError{HTTPStatus: r.Status, Code: code, Msg: r.Msg}
}

func requireOK(r *response) error {
	if r.Code == nil || *r.Code != 200 {
		return r.apiError()
	}
	return nil
}

// checkStop 停机条件：403/409、挑战页、code=-2、锁定/第三方文案。
// 命中返回包装 ErrLocked 的错误；调用方立即停，不重试不重登。
func checkStop(status int, raw []byte, code *int, msg string) error {
	if status == 403 || status == 409 {
		return fmt.Errorf("%w: HTTP %d 疑似 CDN 拦截/挑战页", ErrLocked, status)
	}
	body := string(raw)
	for _, marker := range []string{"Just a moment", "cf-chl", "challenge-platform", "Attention Required"} {
		if strings.Contains(body, marker) {
			return fmt.Errorf("%w: 响应含挑战页特征 %q", ErrLocked, marker)
		}
	}
	if code != nil && *code == -2 {
		return fmt.Errorf("%w: code=-2 msg=%q", ErrLocked, msg)
	}
	for _, marker := range []string{"已被锁定", "已锁定，请联系客服", "第三方客户端", "违规"} {
		if strings.Contains(msg, marker) {
			return fmt.Errorf("%w: 服务端提示 %q", ErrLocked, msg)
		}
	}
	return nil
}

// do 发一次拦截器通道请求（不重试）。
func (c *Client) do(ctx context.Context, method, path string, biz params, body jobj) (*response, error) {
	q := c.interceptorParams(biz)
	return c.execute(ctx, method, c.base+path+"?"+q.encode(), body, hdrXHR)
}

func (c *Client) doManual(ctx context.Context, path, rawQuery string) (*response, error) {
	return c.execute(ctx, http.MethodGet, c.base+path+"?"+rawQuery, nil, hdrXHR)
}

// preflight 复刻浏览器 CORS 预检：每个跨源 POST 前一条 OPTIONS，同 URL
// 全 query，Accept */*、无 sec-ch-ua。
func (c *Client) preflight(ctx context.Context, fullURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodOptions, fullURL, nil)
	if err != nil {
		return err
	}
	h := req.Header
	h.Set("User-Agent", c.userAgent())
	h.Set("Accept", "*/*")
	h.Set("Accept-Language", "zh-CN,zh;q=0.9")
	h.Set("Origin", origin)
	h.Set("Referer", origin+"/")
	h.Set("Access-Control-Request-Method", http.MethodPost)
	h.Set("Access-Control-Request-Headers", "content-type")
	h.Set("Sec-Fetch-Dest", "empty")
	h.Set("Sec-Fetch-Mode", "cors")
	h.Set("Sec-Fetch-Site", "same-site")
	resp, err := c.roundTrip(c.http, req)
	if err != nil {
		return fmt.Errorf("feijipan: 预检失败（浏览器会拦下正式请求，不重试）: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return checkStop(resp.StatusCode, raw, nil, "")
}

func (c *Client) execute(ctx context.Context, method, fullURL string, body jobj, kind headerKind) (*response, error) {
	if method == http.MethodPost && kind == hdrXHR {
		if err := c.preflight(ctx, fullURL); err != nil {
			return nil, err
		}
	}
	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reqBody = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reqBody)
	if err != nil {
		return nil, err
	}
	c.applyHeaders(req, kind, body != nil)
	resp, err := c.roundTrip(c.http, req)
	if err != nil {
		return nil, fmt.Errorf("feijipan: 请求失败（不重试）: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	r := parseResponse(resp, raw)
	if err := checkStop(r.Status, raw, r.Code, r.Msg); err != nil {
		c.clearTokenOnLocked(r.Code)
		return r, err
	}
	return r, nil
}

func parseResponse(resp *http.Response, raw []byte) *response {
	r := &response{Status: resp.StatusCode, Header: resp.Header, Raw: raw}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var parsed map[string]any
	if dec.Decode(&parsed) == nil {
		r.JSON = parsed
		if v, ok := parsed["code"]; ok {
			code := int(asInt64(v))
			r.Code = &code
		}
		r.Msg = asString(parsed["msg"])
	}
	return r
}

// clearTokenOnLocked code=-2 时清本地 token（保留 uuid），不发清理请求。
func (c *Client) clearTokenOnLocked(code *int) {
	if code != nil && *code == -2 {
		c.mu.Lock()
		c.sess.AppToken = ""
		c.mu.Unlock()
	}
}

var errStop = ErrLocked // 内部别名

func isLocked(err error) bool { return errors.Is(err, ErrLocked) }

// roundTrip 发请求并回调 debug hook（不记录敏感值）。
func (c *Client) roundTrip(hc *http.Client, req *http.Request) (*http.Response, error) {
	if c.debugHook == nil {
		return hc.Do(req)
	}
	var remote string
	var reused bool
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil {
				remote = info.Conn.RemoteAddr().String()
			}
			reused = info.Reused
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	start := time.Now()
	resp, err := hc.Do(req)
	ev := DebugEvent{
		Method: req.Method, Host: req.URL.Host, Path: req.URL.Path,
		Elapsed: time.Since(start), RemoteAddr: remote, Reused: reused, Err: err,
	}
	if resp != nil {
		ev.Status = resp.StatusCode
		ev.Server = resp.Header.Get("Server")
		ev.EagleID = resp.Header.Get("EagleId")
		ev.TLS = "plain"
		if resp.TLS != nil {
			ver := map[uint16]string{0x0303: "TLS1.2", 0x0304: "TLS1.3"}[resp.TLS.Version]
			if ver == "" {
				ver = fmt.Sprintf("0x%04x", resp.TLS.Version)
			}
			ev.TLS = fmt.Sprintf("%s/alpn=%q", ver, resp.TLS.NegotiatedProtocol)
		}
	}
	c.debugHook(ev)
	return resp, err
}
