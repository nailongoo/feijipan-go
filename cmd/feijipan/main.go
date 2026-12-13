// feijipan CLI：小飞机网盘 PC 端命令行工具。
//
// session 存 FEIJIPAN_SESSION（默认 ./session.json，0600），
// 密码只读环境变量 FEIJIPAN_PWD，FEIJIPAN_DEBUG=1 逐请求打 debug 行。
// 写命令须逐次 FEIJIPAN_ALLOW_WRITE=1 显式放行（CLI 层安全闸门），
// FEIJIPAN_WRITE_COOLDOWN_MIN 可设登录后写冷却分钟数（默认 0）。
package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	feijipan "github.com/nailongoo/feijipan-go"
)

func sessionPath() string {
	if p := os.Getenv("FEIJIPAN_SESSION"); p != "" {
		return p
	}
	return "session.json"
}

func loadClient() (*feijipan.Client, error) {
	opts := []feijipan.Option{
		feijipan.WithDebugHook(debugHook),
	}
	if v := os.Getenv("FEIJIPAN_WRITE_COOLDOWN_MIN"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			opts = append(opts, feijipan.WithWriteCooldown(time.Duration(n)*time.Minute))
		}
	}
	if v := os.Getenv("FEIJIPAN_DEV_VERSION"); v != "" {
		opts = append(opts, feijipan.WithDevVersion(v))
	}
	c := feijipan.New(opts...)
	data, err := os.ReadFile(sessionPath())
	if err == nil {
		var s feijipan.Session
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, fmt.Errorf("session 文件解析失败: %w", err)
		}
		c.Restore(s)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return c, nil
}

func saveSession(c *feijipan.Client) error {
	data, err := json.MarshalIndent(c.Session(), "", "  ")
	if err != nil {
		return err
	}
	tmp := sessionPath() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, sessionPath())
}

func debugHook(ev feijipan.DebugEvent) {
	if os.Getenv("FEIJIPAN_DEBUG") != "1" {
		return
	}
	if ev.Err != nil {
		fmt.Fprintf(os.Stderr, "[debug] %s %s%s ERR %v elapsed=%s\n",
			ev.Method, ev.Host, ev.Path, ev.Err, ev.Elapsed.Round(time.Millisecond))
		return
	}
	fmt.Fprintf(os.Stderr, "[debug] %s %s%s -> %d elapsed=%s remote=%s reused=%v tls=%s server=%q eagle=%q\n",
		ev.Method, ev.Host, ev.Path, ev.Status, ev.Elapsed.Round(time.Millisecond),
		ev.RemoteAddr, ev.Reused, ev.TLS, ev.Server, ev.EagleID)
}

var writeCmds = map[string]bool{
	"mkdir": true, "upload": true, "share": true, "unshare": true,
	"rename": true, "move": true, "delete": true, "resume": true,
	"purge": true, "deletefolder": true,
}

func parseID(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("id 须为数字: %s", s)
	}
	return n, nil
}

func parseIDs(s string) ([]int64, error) {
	if s == "" {
		return nil, nil
	}
	var out []int64
	for _, part := range strings.Split(s, ",") {
		n, err := parseID(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func printFiles(items []feijipan.File) {
	for _, f := range items {
		fmt.Printf("  fileId=%d folderId=%d fileType=%d sizeKB=%d name=%s\n",
			f.FileID, f.FolderID, f.FileType, f.SizeKB, f.Name)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `用法: feijipan <子命令> [参数]
  login [--no-warmup] <手机号>        密码登录（密码从 env FEIJIPAN_PWD 读），默认带启动链
  whoami                              account + info
  devices                             设备列表
  list [folderId]                     进目录（path + list，默认根目录）
  search <关键词> [folderId]           当前目录内搜索
  mkdir <name> [parentId]             建文件夹
  rename <file|folder> <id> <新名> [描述]
  move <targetId> <fileIds逗号> [folderIds逗号]
  upload <localfile> <folderId>       上传（秒传/COS 分片）
  download <fileId> [outPath]         下载（默认 ./download-<fileId>.bin）
  dllink <fileId>                     只取直链（打码显示形态，完整链接写 stdout 末行）
  folderdl <folderId>                 文件夹下载展开列表
  share <fileId> [提取码]              建分享（默认 7 天无码）
  sharelist                           分享列表
  unshare <shareId>                   取消分享
  delete <fileId>                     移入回收站
  deletefolder <folderId> [purge]     文件夹移入回收站/彻底删除
  recycle                             回收站列表
  resume <fileId>                     从回收站恢复
  purge <fileId>                      彻底删除
环境变量: FEIJIPAN_PWD / FEIJIPAN_SESSION / FEIJIPAN_DEBUG /
  FEIJIPAN_ALLOW_WRITE（写命令须逐次 =1）/ FEIJIPAN_WRITE_COOLDOWN_MIN /
  FEIJIPAN_DEV_VERSION`)
}

func run(args []string) error {
	if len(args) < 1 {
		usage()
		return errors.New("缺子命令")
	}
	cmd, rest := args[0], args[1:]
	if writeCmds[cmd] && os.Getenv("FEIJIPAN_ALLOW_WRITE") != "1" {
		return fmt.Errorf("写命令 %s 被 CLI 闸门拦下（未发请求）：确认后逐次设置 FEIJIPAN_ALLOW_WRITE=1", cmd)
	}
	c, err := loadClient()
	if err != nil {
		return err
	}
	ctx := context.Background()
	defer func() { _ = saveSession(c) }()

	switch cmd {
	case "login":
		warmup := true
		var positional []string
		for _, a := range rest {
			if a == "--no-warmup" {
				warmup = false
			} else {
				positional = append(positional, a)
			}
		}
		if len(positional) != 1 {
			return errors.New("用法: FEIJIPAN_PWD=... feijipan login [--no-warmup] <手机号>")
		}
		pwd := os.Getenv("FEIJIPAN_PWD")
		if pwd == "" {
			return errors.New("未设置 FEIJIPAN_PWD（密码只从 env 读）")
		}
		if err := c.Login(ctx, positional[0], pwd, &feijipan.LoginOptions{NoWarmup: !warmup}); err != nil {
			return err
		}
		fmt.Println("登录成功，session 已存", sessionPath())
		return nil
	case "whoami":
		acct, err := c.Account(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("userId=%d account=%d isVip=%d totalSizeKB=%d usedSizeKB=%d\n",
			acct.UserID, acct.Account, acct.IsVip, acct.CapacityKB(), acct.UsedSizeKB)
		info, err := c.Info(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("userName=%s isVip=%d\n", info.UserName, info.IsVip)
		return nil
	case "devices":
		devs, err := c.Devices(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("设备记录 %d 条:\n", len(devs))
		for _, d := range devs {
			cur := ""
			if d.Current {
				cur = "  <- 当前"
			}
			fmt.Printf("  logId=%d devType=%d devModel=%s devVersion=%s addTime=%s%s\n",
				d.LogID, d.DevType, d.DevModel, d.DevVersion, d.AddTime, cur)
		}
		return nil
	case "list":
		folder := int64(0)
		if len(rest) > 0 {
			if folder, err = parseID(rest[0]); err != nil {
				return err
			}
		}
		if _, err := c.Path(ctx, folder); err != nil {
			return err
		}
		res, err := c.List(ctx, folder)
		if err != nil {
			return err
		}
		fmt.Printf("folderId=%d totalPage=%d 本页 %d 条:\n", folder, res.TotalPage, len(res.Items))
		printFiles(res.Items)
		return nil
	case "search":
		if len(rest) < 1 || len(rest) > 2 {
			return errors.New("用法: feijipan search <关键词> [folderId]")
		}
		folder := int64(0)
		if len(rest) == 2 {
			if folder, err = parseID(rest[1]); err != nil {
				return err
			}
		}
		res, err := c.Search(ctx, rest[0], folder)
		if err != nil {
			return err
		}
		fmt.Printf("搜索 %q %d 条:\n", rest[0], len(res.Items))
		printFiles(res.Items)
		return nil
	case "mkdir":
		if len(rest) < 1 || len(rest) > 2 {
			return errors.New("用法: feijipan mkdir <name> [parentId]")
		}
		parent := int64(0)
		if len(rest) == 2 {
			if parent, err = parseID(rest[1]); err != nil {
				return err
			}
		}
		id, err := c.Mkdir(ctx, parent, rest[0])
		if err != nil {
			return err
		}
		fmt.Printf("文件夹已建 folderId=%d name=%s\n", id, rest[0])
		return nil
	case "rename":
		if len(rest) < 3 || len(rest) > 4 {
			return errors.New("用法: feijipan rename <file|folder> <id> <新名> [描述]")
		}
		id, err := parseID(rest[1])
		if err != nil {
			return err
		}
		desc := ""
		if len(rest) == 4 {
			desc = rest[3]
		}
		switch rest[0] {
		case "file":
			return c.RenameFile(ctx, id, rest[2], desc)
		case "folder":
			return c.RenameFolder(ctx, id, rest[2], desc)
		default:
			return errors.New("kind 须为 file 或 folder")
		}
	case "move":
		if len(rest) < 2 || len(rest) > 3 {
			return errors.New("用法: feijipan move <targetId> <fileIds逗号> [folderIds逗号]")
		}
		target, err := parseID(rest[0])
		if err != nil {
			return err
		}
		fileIDs, err := parseIDs(rest[1])
		if err != nil {
			return err
		}
		var folderIDs []int64
		if len(rest) == 3 {
			if folderIDs, err = parseIDs(rest[2]); err != nil {
				return err
			}
		}
		return c.Move(ctx, target, fileIDs, folderIDs)
	case "upload":
		if len(rest) != 2 {
			return errors.New("用法: feijipan upload <localfile> <folderId>")
		}
		folder, err := parseID(rest[1])
		if err != nil {
			return err
		}
		res, err := c.UploadFile(ctx, folder, rest[0], func(stage string, done, total int64) {
			fmt.Fprintf(os.Stderr, "\r%s %d/%d", stage, done, total)
		})
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		fmt.Printf("上传完成 fileId=%d instant=%v md5=%s size=%d\n", res.FileID, res.Instant, res.MD5, res.Size)
		return nil
	case "download":
		if len(rest) < 1 || len(rest) > 2 {
			return errors.New("用法: feijipan download <fileId> [outPath]")
		}
		fileID, err := parseID(rest[0])
		if err != nil {
			return err
		}
		out := fmt.Sprintf("download-%d.bin", fileID)
		if len(rest) == 2 {
			out = rest[1]
		}
		var buf bytes.Buffer
		n, err := c.Download(ctx, fileID, &buf)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil && filepath.Dir(out) != "." {
			return err
		}
		if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
			return err
		}
		sum := md5.Sum(buf.Bytes())
		fmt.Printf("已保存 %s（%d 字节）md5=%s\n", out, n, hex.EncodeToString(sum[:]))
		return nil
	case "dllink":
		if len(rest) != 1 {
			return errors.New("用法: feijipan dllink <fileId>")
		}
		fileID, err := parseID(rest[0])
		if err != nil {
			return err
		}
		link, err := c.DownloadLink(ctx, fileID)
		if err != nil {
			return err
		}
		fmt.Println(link)
		return nil
	case "folderdl":
		if len(rest) != 1 {
			return errors.New("用法: feijipan folderdl <folderId>")
		}
		folder, err := parseID(rest[0])
		if err != nil {
			return err
		}
		items, err := c.FolderDownload(ctx, folder)
		if err != nil {
			return err
		}
		fmt.Printf("文件夹展开 %d 个文件:\n", len(items))
		printFiles(items)
		return nil
	case "share":
		if len(rest) < 1 || len(rest) > 2 {
			return errors.New("用法: feijipan share <fileId> [提取码]")
		}
		fileID, err := parseID(rest[0])
		if err != nil {
			return err
		}
		opts := &feijipan.ShareOptions{}
		if len(rest) == 2 {
			opts.Code = rest[1]
		}
		link, err := c.Share(ctx, fileID, opts)
		if err != nil {
			return err
		}
		fmt.Println(link)
		return nil
	case "sharelist":
		shares, err := c.ShareList(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("分享 %d 条:\n", len(shares))
		for _, s := range shares {
			fmt.Printf("  shareId=%d status=%d term=%d\n", s.ShareID, s.Status, s.Term)
		}
		return nil
	case "unshare":
		if len(rest) != 1 {
			return errors.New("用法: feijipan unshare <shareId>")
		}
		id, err := parseID(rest[0])
		if err != nil {
			return err
		}
		return c.Unshare(ctx, id)
	case "delete":
		if len(rest) != 1 {
			return errors.New("用法: feijipan delete <fileId>")
		}
		id, err := parseID(rest[0])
		if err != nil {
			return err
		}
		return c.Delete(ctx, id)
	case "deletefolder":
		if len(rest) < 1 || len(rest) > 2 {
			return errors.New("用法: feijipan deletefolder <folderId> [purge]")
		}
		id, err := parseID(rest[0])
		if err != nil {
			return err
		}
		if len(rest) == 2 && rest[1] == "purge" {
			return c.PurgeFolder(ctx, id)
		}
		return c.DeleteFolder(ctx, id)
	case "recycle":
		res, err := c.RecycleList(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("回收站 %d 条:\n", len(res.Items))
		printFiles(res.Items)
		return nil
	case "resume":
		if len(rest) != 1 {
			return errors.New("用法: feijipan resume <fileId>")
		}
		id, err := parseID(rest[0])
		if err != nil {
			return err
		}
		return c.Resume(ctx, id)
	case "purge":
		if len(rest) != 1 {
			return errors.New("用法: feijipan purge <fileId>")
		}
		id, err := parseID(rest[0])
		if err != nil {
			return err
		}
		return c.Purge(ctx, id)
	default:
		usage()
		return fmt.Errorf("未知子命令 %s", cmd)
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, feijipan.ErrLocked) {
			fmt.Fprintln(os.Stderr, "停机:", err)
		} else {
			fmt.Fprintln(os.Stderr, "错误:", err)
		}
		os.Exit(1)
	}
}
