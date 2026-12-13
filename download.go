package feijipan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// downloadQuery iframe 手工拼参：固定序、无 extra、不编码，
// timestamp 与 auth 同一毫秒，enable=1（直选）/0（文件夹展开）。
func (c *Client) downloadQuery(fileID int64, enable int, ms int64) params {
	s := c.Session()
	return params{
		p("uuid", s.UUID),
		p("devType", "6"),
		p("devCode", s.UUID),
		p("devModel", s.DevModel),
		p("devVersion", s.DevVersion),
		p("appVersion", ""),
		p("timestamp", encryptHex(strconv.FormatInt(ms, 10))),
		p("appToken", s.AppToken),
		p("enable", strconv.Itoa(enable)),
		p("downloadId", encryptHex(idStr(fileID)+"|"+idStr(s.UserID))),
		p("auth", encryptHex(idStr(fileID)+"|"+strconv.FormatInt(ms, 10))),
	}
}

// DownloadLink 只取签名直链（302 Location），不下载 body。
// 直链带签名与过期，勿外传、勿长期缓存。
func (c *Client) DownloadLink(ctx context.Context, fileID int64) (string, error) {
	if err := c.requireToken(); err != nil {
		return "", err
	}
	if c.Session().UserID == 0 {
		return "", errors.New("feijipan: session 无 userId，先 Account")
	}
	ms := time.Now().UnixMilli()
	u := c.base + "/ws/file/redirect?" + c.downloadQuery(fileID, 1, ms).rawEncode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	c.applyHeaders(req, hdrNav, false)
	resp, err := c.roundTrip(c.http, req)
	if err != nil {
		return "", fmt.Errorf("feijipan: redirect 请求失败（不重试）: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusMovedPermanently {
		loc := resp.Header.Get("Location")
		if loc == "" {
			return "", errors.New("feijipan: redirect 无 Location 头")
		}
		if strings.HasPrefix(loc, "/") {
			loc = c.base + loc
		}
		return loc, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	r := parseResponse(resp, raw)
	if err := checkStop(r.Status, raw, r.Code, r.Msg); err != nil {
		c.clearTokenOnLocked(r.Code)
		return "", err
	}
	if r.Code != nil && *r.Code != 200 {
		return "", r.apiError()
	}
	return "", fmt.Errorf("feijipan: redirect 返回 HTTP %d 且无直链（可能直接回文件流，用 Download）", resp.StatusCode)
}

// Download 下载文件到 w，返回字节数。官方下载后不刷任何列表，SDK 也不刷。
func (c *Client) Download(ctx context.Context, fileID int64, w io.Writer) (int64, error) {
	link, err := c.DownloadLink(ctx, fileID)
	if err != nil {
		return 0, err
	}
	c.gap()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return 0, err
	}
	c.applyHeaders(req, hdrNav, false)
	req.Header.Set("Referer", "https://api.feijipan.com/")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := c.roundTrip(c.cosHTTP, req)
	if err != nil {
		return 0, fmt.Errorf("feijipan: 直链下载失败（不重试）: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("feijipan: 直链下载 HTTP %d，停下不重试", resp.StatusCode)
	}
	return io.Copy(w, resp.Body)
}
