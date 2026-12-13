package feijipan

import (
	"context"
	"fmt"
	"net/http"
)

// ShareOptions 建分享参数。零值 = 官方默认：term=7 天、无提取码、
// showRecommend=0、其余 show*=1。
type ShareOptions struct {
	Code string // 提取码，4 位字母数字；空=无提取码
	Term int    // 有效期天数，0 表示默认 7
}

// Share 为文件建分享，返回分享链接。
// 同文件重复建分享服务端返回同一 shareId/链接（幂等）。
// 官方创建后不发后续请求，SDK 也不刷。
func (c *Client) Share(ctx context.Context, fileID int64, opts *ShareOptions) (string, error) {
	return c.share(ctx, []int64{fileID}, nil, opts)
}

// ShareFolder 为文件夹建分享。
func (c *Client) ShareFolder(ctx context.Context, folderID int64, opts *ShareOptions) (string, error) {
	return c.share(ctx, nil, []int64{folderID}, opts)
}

func (c *Client) share(ctx context.Context, fileIDs, folderIDs []int64, opts *ShareOptions) (string, error) {
	if err := c.requireWriteGate(); err != nil {
		return "", err
	}
	if err := c.requireToken(); err != nil {
		return "", err
	}
	code, term := "", 7
	if opts != nil {
		code = opts.Code
		if opts.Term > 0 {
			term = opts.Term
		}
	}
	if code != "" && len(code) != 4 {
		return "", fmt.Errorf("feijipan: 提取码须 4 位字母数字")
	}
	body := jobj{
		jf("shareId", ""), jf("fileIds", joinIDs(fileIDs)), jf("folderIds", joinIDs(folderIDs)),
		jf("code", code), jf("amt", ""), jf("term", term), jf("showRecommend", 0),
		jf("showUpTime", 1), jf("showDownloads", 1), jf("showComments", 1),
		jf("showStars", 1), jf("showLikes", 1),
	}
	r, err := c.do(ctx, http.MethodPost, "/app/share/url", nil, body)
	if err != nil {
		return "", err
	}
	if err := requireOK(r); err != nil {
		return "", err
	}
	return asString(dig(r.JSON, "shareUrl")), nil
}

// ShareList 分享列表。
func (c *Client) ShareList(ctx context.Context) ([]Share, error) {
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	r, err := c.do(ctx, http.MethodGet, "/app/record/share/list",
		params{p("offset", "1"), p("limit", "110")}, nil)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	raw, _ := dig(r.JSON, "list").([]any)
	out := make([]Share, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, Share{
				ShareID:  asInt64(m["shareId"]),
				Status:   int(asInt64(m["status"])),
				Term:     int(asInt64(m["term"])),
				ShareURL: asString(m["shareUrl"]),
				Raw:      m,
			})
		}
	}
	return out, nil
}

// Unshare 取消分享。成功后按官方刷分享列表。
func (c *Client) Unshare(ctx context.Context, shareIDs ...int64) error {
	if err := c.requireWriteGate(); err != nil {
		return err
	}
	if err := c.requireToken(); err != nil {
		return err
	}
	r, err := c.do(ctx, http.MethodPost, "/app/share/cancel", nil,
		jobj{jf("shareIds", joinIDs(shareIDs))})
	if err != nil {
		return err
	}
	if err := requireOK(r); err != nil {
		return err
	}
	if !c.refresh {
		return nil
	}
	c.gap()
	_, err = c.ShareList(ctx)
	return err
}
