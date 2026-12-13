package feijipan

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"time"
)

var phoneRe = regexp.MustCompile(`^1[3-9]\d{9}$`)

// LoginOptions 控制登录行为。nil 表示默认：vip 预热 + 启动链全走。
type LoginOptions struct {
	// NoWarmup 关掉 vip/list 预热与登录后启动链（少发请求，
	// 但行为与官方网页端不一致，风控面更扎眼，不建议）。
	NoWarmup bool
}

// Login 手机号+密码登录。成功后 token 存入 Client（用 Session() 持久化）。
// 密码明文走 HTTPS body，与官方一致；SDK 不保存密码。
// 登录失败不要循环重试——反复密码错误会加重账号风险。
func (c *Client) Login(ctx context.Context, phone, password string, opts *LoginOptions) error {
	if !phoneRe.MatchString(phone) {
		return fmt.Errorf("feijipan: 手机号格式不对")
	}
	if len(password) < 6 || len(password) > 18 {
		return fmt.Errorf("feijipan: 密码长度须 6-18 位（官方前端校验）")
	}
	warmup := opts == nil || !opts.NoWarmup
	if warmup {
		if err := c.warmupVip(ctx); err != nil {
			return err
		}
		c.gap()
	}
	body := jobj{jf("loginName", phone), jf("loginPwd", password)}
	r, err := c.do(ctx, http.MethodPost, "/ws/login", nil, body)
	if err != nil {
		return err
	}
	if err := requireOK(r); err != nil {
		return err
	}
	token := asString(dig(r.JSON, "data", "appToken"))
	if token == "" {
		token = asString(dig(r.JSON, "appToken"))
	}
	if token == "" {
		return errors.New("feijipan: 登录 code=200 但响应里没找到 appToken，停下人工核对")
	}
	c.mu.Lock()
	c.sess.AppToken = token
	c.sess.LoginAt = time.Now()
	c.mu.Unlock()
	if warmup {
		c.gap()
		return c.startupChain(ctx)
	}
	return nil
}

// warmupVip 页面挂载前唯一预热请求；普通失败不阻断（官方如此），
// 停机条件仍返回 ErrLocked。
func (c *Client) warmupVip(ctx context.Context) error {
	r, err := c.doManual(ctx, "/ws/buy/vip/list", c.vipWarmupParams().rawEncode())
	if err != nil {
		if isLocked(err) {
			return err
		}
		return nil
	}
	_ = r
	return nil
}

// startupChain 登录后启动链：六个请求并行发出（与官方网页端一致）。
// 单路业务失败不阻断，锁定立停。
func (c *Client) startupChain(ctx context.Context) error {
	steps := []func() error{
		func() error { _, err := c.Account(ctx); return err },
		func() error { _, err := c.Info(ctx); return err },
		func() error {
			_, err := c.do(ctx, http.MethodGet, "/app/user/notice/list", nil, nil)
			return err
		},
		func() error {
			_, err := c.do(ctx, http.MethodGet, "/ws/activity/banner/info", nil, nil)
			return err
		},
		func() error { _, err := c.Path(ctx, 0); return err },
		func() error { _, err := c.List(ctx, 0); return err },
	}
	errs := make([]error, len(steps))
	var wg sync.WaitGroup
	for i, run := range steps {
		wg.Add(1)
		go func(i int, run func() error) {
			defer wg.Done()
			errs[i] = run()
		}(i, run)
	}
	wg.Wait()
	for _, err := range errs {
		if isLocked(err) {
			return err
		}
	}
	return nil
}

// Account 拉 account/map 并回填 session 的 userId/account。
func (c *Client) Account(ctx context.Context) (*Account, error) {
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	r, err := c.do(ctx, http.MethodGet, "/app/user/account/map", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	m, _ := dig(r.JSON, "map").(map[string]any)
	acct := &Account{
		UserID:         asInt64(m["userId"]),
		Account:        asInt64(m["account"]),
		TotalSizeKB:    asInt64(m["totalSize"]),
		ContractSizeKB: asInt64(m["contractSize"]),
		VipSizeKB:      asInt64(m["vipSize"]),
		RewardSizeKB:   asInt64(m["rewardSize"]),
		UsedSizeKB:     asInt64(m["usedSize"]),
		IsVip:          int(asInt64(m["isVip"])),
		VipID:          asInt64(m["vipId"]),
		Raw:            m,
	}
	c.mu.Lock()
	if acct.UserID != 0 {
		c.sess.UserID = acct.UserID
	}
	if acct.Account != 0 {
		c.sess.Account = acct.Account
	}
	c.mu.Unlock()
	return acct, nil
}

// Info 拉 info/map。
func (c *Client) Info(ctx context.Context) (*Info, error) {
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	r, err := c.do(ctx, http.MethodGet, "/app/user/info/map", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	m, _ := dig(r.JSON, "map").(map[string]any)
	return &Info{
		UserID:   asInt64(m["userId"]),
		Account:  asInt64(m["account"]),
		UserName: asString(m["userName"]),
		IsVip:    int(asInt64(m["isVip"])),
		Raw:      m,
	}, nil
}

// Devices 设备列表（不在启动链内，显式调用才查）。
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	r, err := c.do(ctx, http.MethodPost, "/app/user/login/list", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	raw, _ := dig(r.JSON, "list").([]any)
	myToken := c.Session().AppToken
	out := make([]Device, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		tok := asString(m["appToken"])
		delete(m, "appToken") // 不外泄任何设备 token
		out = append(out, Device{
			LogID:      asInt64(m["logId"]),
			DevType:    int(asInt64(m["devType"])),
			DevModel:   asString(m["devModel"]),
			DevVersion: asString(m["devVersion"]),
			AddTime:    asString(m["addTime"]),
			Current:    tok != "" && tok == myToken,
			Raw:        m,
		})
	}
	return out, nil
}
