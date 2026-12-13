package feijipan

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

func listBiz(folderID int64) params {
	return params{p("offset", "1"), p("limit", "110"), p("folderId", idStr(folderID)), p("type", "0")}
}

func (c *Client) fetchFileList(ctx context.Context, folderID int64) (ListResult, error) {
	r, err := c.do(ctx, http.MethodGet, "/app/record/file/list", listBiz(folderID), nil)
	if err != nil {
		return ListResult{}, err
	}
	if err := requireOK(r); err != nil {
		return ListResult{}, err
	}
	return parseList(r), nil
}

// refreshList 操作后刷新（官方行为，可用 WithRefresh(false) 关）。
func (c *Client) refreshList(ctx context.Context, folderID int64) error {
	if !c.refresh {
		return nil
	}
	c.gap()
	_, err := c.fetchFileList(ctx, folderID)
	return err
}

// Path 面包屑（官方进目录先发它再发 file/list）。
func (c *Client) Path(ctx context.Context, folderID int64) ([]PathItem, error) {
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	r, err := c.do(ctx, http.MethodGet, "/app/record/search/path",
		params{p("folderId", idStr(folderID))}, nil)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	raw, _ := dig(r.JSON, "list").([]any)
	out := make([]PathItem, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			name := asString(m["folderName"])
			if name == "" {
				name = asString(m["fileName"])
			}
			out = append(out, PathItem{FolderID: asInt64(m["folderId"]), Name: name, Raw: m})
		}
	}
	return out, nil
}

// List 列目录一页（limit=110，官方口径）。folderID=0 为根目录。
// 注意：官方进目录是 Path+List 两连发；SDK List 只发 file/list，
// 需要完全复刻进目录行为时先调 Path 再调 List（CLI list 即如此）。
func (c *Client) List(ctx context.Context, folderID int64) (ListResult, error) {
	if err := c.requireToken(); err != nil {
		return ListResult{}, err
	}
	return c.fetchFileList(ctx, folderID)
}

// Search 当前目录内搜索。code/status=-1 返回 ErrRateLimited，停手勿重试。
func (c *Client) Search(ctx context.Context, keyword string, folderID int64) (ListResult, error) {
	if err := c.requireToken(); err != nil {
		return ListResult{}, err
	}
	biz := params{
		p("offset", "1"), p("limit", "110"), p("search", keyword),
		p("folderId", idStr(folderID)), p("type", "0"),
	}
	r, err := c.do(ctx, http.MethodGet, "/app/record/search/list", biz, nil)
	if err != nil {
		return ListResult{}, err
	}
	status := asInt64(dig(r.JSON, "status"))
	if (r.Code != nil && *r.Code == -1) || status == -1 {
		return ListResult{}, ErrRateLimited
	}
	if err := requireOK(r); err != nil {
		return ListResult{}, err
	}
	return parseList(r), nil
}

// Mkdir 在 parentID 下建文件夹，返回新 folderId（0 表示响应未带，
// 已刷新列表可自行核对）。成功后按官方刷新父目录列表。
func (c *Client) Mkdir(ctx context.Context, parentID int64, name string) (int64, error) {
	if err := c.requireWriteGate(); err != nil {
		return 0, err
	}
	if err := c.requireToken(); err != nil {
		return 0, err
	}
	body := jobj{jf("folderId", idStr(parentID)), jf("folderName", name), jf("folderDesc", "")}
	r, err := c.do(ctx, http.MethodPost, "/app/file/folder/save", nil, body)
	if err != nil {
		return 0, err
	}
	if err := requireOK(r); err != nil {
		return 0, err
	}
	var newID int64
	if list, ok := dig(r.JSON, "list").([]any); ok && len(list) > 0 {
		if m, ok := list[0].(map[string]any); ok {
			newID = asInt64(m["id"])
			if newID == 0 {
				newID = asInt64(m["folderId"])
			}
		}
	}
	if err := c.refreshList(ctx, parentID); err != nil {
		return newID, err
	}
	return newID, nil
}

// RenameFile 重命名文件。desc 为文件描述，官方回传原值；
// 不知道原值时传 ""（会清空描述，与官方行为一致）。
func (c *Client) RenameFile(ctx context.Context, fileID int64, name, desc string) error {
	return c.rename(ctx, "/app/file/edit",
		jobj{jf("fileId", fileID), jf("fileName", name), jf("fileDesc", desc)})
}

// RenameFolder 重命名文件夹，desc 同 RenameFile。
func (c *Client) RenameFolder(ctx context.Context, folderID int64, name, desc string) error {
	return c.rename(ctx, "/app/file/folder/edit",
		jobj{jf("folderId", folderID), jf("folderName", name), jf("folderDesc", desc)})
}

func (c *Client) rename(ctx context.Context, path string, body jobj) error {
	if err := c.requireWriteGate(); err != nil {
		return err
	}
	if err := c.requireToken(); err != nil {
		return err
	}
	r, err := c.do(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return err
	}
	if err := requireOK(r); err != nil {
		return err
	}
	return c.refreshList(ctx, 0)
}

func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = idStr(id)
	}
	return strings.Join(parts, ",")
}

// Move 把文件/文件夹移到 targetID。官方打开移动对话框先拉根目录
// 文件夹列表，SDK 照做（refresh 开时）。
func (c *Client) Move(ctx context.Context, targetID int64, fileIDs, folderIDs []int64) error {
	if err := c.requireWriteGate(); err != nil {
		return err
	}
	if err := c.requireToken(); err != nil {
		return err
	}
	if c.refresh {
		rf, err := c.do(ctx, http.MethodGet, "/app/record/folder/list",
			params{p("offset", "1"), p("limit", "110"), p("folderId", "0")}, nil)
		if err != nil {
			return err
		}
		if err := requireOK(rf); err != nil {
			return err
		}
		c.gap()
	}
	body := jobj{jf("fileIds", joinIDs(fileIDs)), jf("folderIds", joinIDs(folderIDs)), jf("targetId", targetID)}
	r, err := c.do(ctx, http.MethodPost, "/app/file/folder/move", nil, body)
	if err != nil {
		return err
	}
	if err := requireOK(r); err != nil {
		return err
	}
	return c.refreshList(ctx, 0)
}

// deleteInternal status=0 移入回收站，-1 彻底删除。
func (c *Client) deleteInternal(ctx context.Context, fileIDs, folderIDs []int64, status int) error {
	if err := c.requireWriteGate(); err != nil {
		return err
	}
	if err := c.requireToken(); err != nil {
		return err
	}
	body := jobj{jf("fileIds", joinIDs(fileIDs)), jf("folderIds", joinIDs(folderIDs)), jf("status", status)}
	r, err := c.do(ctx, http.MethodPost, "/app/file/delete", nil, body)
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
	if status == 0 {
		_, err := c.fetchFileList(ctx, 0)
		return err
	}
	if _, err := c.RecycleList(ctx); err != nil {
		return err
	}
	c.gap()
	_, err = c.Account(ctx)
	return err
}

// Delete 把文件移入回收站。
func (c *Client) Delete(ctx context.Context, fileIDs ...int64) error {
	return c.deleteInternal(ctx, fileIDs, nil, 0)
}

// DeleteFolder 把文件夹移入回收站。
func (c *Client) DeleteFolder(ctx context.Context, folderIDs ...int64) error {
	return c.deleteInternal(ctx, nil, folderIDs, 0)
}

// Purge 彻底删除文件（须已在回收站）。
func (c *Client) Purge(ctx context.Context, fileIDs ...int64) error {
	return c.deleteInternal(ctx, fileIDs, nil, -1)
}

// PurgeFolder 彻底删除文件夹（须已在回收站）。
func (c *Client) PurgeFolder(ctx context.Context, folderIDs ...int64) error {
	return c.deleteInternal(ctx, nil, folderIDs, -1)
}

// Resume 从回收站恢复文件。
func (c *Client) Resume(ctx context.Context, fileIDs ...int64) error {
	return c.resume(ctx, fileIDs, nil)
}

// ResumeFolder 从回收站恢复文件夹。
func (c *Client) ResumeFolder(ctx context.Context, folderIDs ...int64) error {
	return c.resume(ctx, nil, folderIDs)
}

func (c *Client) resume(ctx context.Context, fileIDs, folderIDs []int64) error {
	if err := c.requireWriteGate(); err != nil {
		return err
	}
	if err := c.requireToken(); err != nil {
		return err
	}
	body := jobj{jf("fileIds", joinIDs(fileIDs)), jf("folderIds", joinIDs(folderIDs))}
	r, err := c.do(ctx, http.MethodPost, "/app/file/resume", nil, body)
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
	_, err = c.RecycleList(ctx)
	return err
}

// RecycleList 回收站列表。
func (c *Client) RecycleList(ctx context.Context) (ListResult, error) {
	if err := c.requireToken(); err != nil {
		return ListResult{}, err
	}
	r, err := c.do(ctx, http.MethodGet, "/app/record/recycle/list",
		params{p("offset", "1"), p("limit", "110")}, nil)
	if err != nil {
		return ListResult{}, err
	}
	if err := requireOK(r); err != nil {
		return ListResult{}, err
	}
	return parseList(r), nil
}

// FolderDownload 文件夹下载展开：返回逐文件列表（官方无真打包 zip，
// 网页端逐个触发下载）。enable=0 的展开下载语义见 DownloadLink。
func (c *Client) FolderDownload(ctx context.Context, folderID int64) ([]File, error) {
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	userID := c.Session().UserID
	if userID == 0 {
		return nil, fmt.Errorf("feijipan: session 无 userId，先 Account")
	}
	biz := params{p("downloadId", encryptHex(idStr(folderID)+"|"+idStr(userID)))}
	r, err := c.do(ctx, http.MethodGet, "/ws/folder/download", biz, nil)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	return parseList(r).Items, nil
}
