# feijipan-go

小飞机网盘（feijipan.com）PC 网页端的 Go SDK + CLI。零第三方依赖，Go 1.20+。

请求行为尽量贴近官方 PC 网页端：query 参数插入序与编码方式、POST 前的
CORS 预检、请求头、登录后的启动请求、操作后刷新列表、COS 分片上传等，
都按官方网页端的实际行为复刻，目的是让服务端看到的请求形态与浏览器一致。

> **非官方项目**：本 SDK 与小飞机网盘官方无关，未获得官方授权或背书。
> 使用第三方客户端可能违反服务条款，并存在账号被限制或锁定的风险，
> 请先读完下面的「注意事项」再决定是否使用，后果自负。

## 安装

```bash
go get github.com/nailongoo/feijipan-go
go install github.com/nailongoo/feijipan-go/cmd/feijipan@latest
```

## 快速开始

```go
package main

import (
	"context"
	"fmt"
	"log"

	feijipan "github.com/nailongoo/feijipan-go"
)

func main() {
	ctx := context.Background()
	c := feijipan.New()
	if err := c.Login(ctx, "13800000000", "your-password", nil); err != nil {
		log.Fatal(err)
	}
	// 把 c.Session() 持久化保存（含 uuid + appToken），
	// 下次用 c.Restore(session) 恢复，免重复登录。

	// 列根目录
	res, err := c.List(ctx, 0)
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range res.Items {
		fmt.Println(f.FileID, f.FolderID, f.Name)
	}

	// 上传（支持秒传）
	up, err := c.UploadFile(ctx, 0, "./hello.txt", nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("uploaded", up.FileID, "instant:", up.Instant)

	// 取下载直链（带签名、会过期，勿外传）
	link, err := c.DownloadLink(ctx, up.FileID)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("download:", link)

	// 建分享（默认 7 天、无提取码；同文件重复建返回同一链接）
	share, err := c.Share(ctx, up.FileID, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("share:", share)
}
```

## API 一览

| 方法 | 说明 |
|---|---|
| `New(opts...)` | 构造客户端 |
| `Login(ctx, phone, pwd, opts)` | 手机号+密码登录，含官方启动请求 |
| `Session()` / `Restore(s)` | 登录态持久化 / 恢复 |
| `Account(ctx)` / `Info(ctx)` | 账号容量 / 个人信息 |
| `Devices(ctx)` | 设备列表（不暴露各设备 token） |
| `Path(ctx, folderID)` / `List(ctx, folderID)` | 面包屑 / 列目录（每页 110 条） |
| `Search(ctx, kw, folderID)` | 当前目录内搜索，限流返回 `ErrRateLimited` |
| `Mkdir(ctx, parentID, name)` | 建文件夹，返回 folderId |
| `Upload(ctx, folderID, name, size, io.ReaderAt, progress)` | 上传，秒传 + COS 分片 |
| `UploadFile(ctx, folderID, path, progress)` | 上传本地文件 |
| `DownloadLink(ctx, fileID)` | 只取签名直链 |
| `Download(ctx, fileID, w)` | 下载到 writer |
| `FolderDownload(ctx, folderID)` | 文件夹展开为逐文件列表 |
| `Share(ctx, fileID, opts)` / `ShareFolder` | 建分享，默认 7 天无提取码，幂等 |
| `ShareList(ctx)` / `Unshare(ctx, ids...)` | 分享列表 / 取消分享 |
| `RenameFile` / `RenameFolder` | 重命名 |
| `Move(ctx, targetID, fileIDs, folderIDs)` | 移动 |
| `Delete` / `DeleteFolder` | 移入回收站 |
| `Resume` / `ResumeFolder` | 从回收站恢复 |
| `Purge` / `PurgeFolder` | 彻底删除 |
| `RecycleList(ctx)` | 回收站列表 |

ID 全部为 `int64`。结构体带 `Raw map[string]any` 保留未类型化的原始字段。

错误类型：`APIError{HTTPStatus, Code, Msg}`；账号锁定语义包装为
`ErrLocked`；限流为 `ErrRateLimited`；未登录为 `ErrNotLoggedIn`。

常用 Options：`WithUUID`（固定设备 uuid）、`WithDevVersion`（浏览器大版本，
UA / sec-ch-ua / devVersion 三处同源）、`WithHTTPClient`（自定义代理、TLS）、
`WithRefresh`（操作后刷新，默认开）、`WithRequestGap`（请求间隔，默认
200–600ms 随机）、`WithWriteCooldown`（登录后写操作冷却，默认关）、
`WithDebugHook`（逐请求调试回调，不含敏感值）。

## CLI

```bash
export FEIJIPAN_PWD='your-password'   # 密码只读环境变量
feijipan login 13800000000            # session 存 ./session.json（0600）
feijipan list
FEIJIPAN_ALLOW_WRITE=1 feijipan mkdir my-folder
FEIJIPAN_ALLOW_WRITE=1 feijipan upload ./hello.txt 0
feijipan dllink <fileId>
```

子命令：login / whoami / devices / list / search / mkdir / rename / move /
upload / download / dllink / folderdl / share / sharelist / unshare /
delete / deletefolder / recycle / resume / purge。

环境变量：`FEIJIPAN_PWD`、`FEIJIPAN_SESSION`（session 文件路径）、
`FEIJIPAN_DEBUG=1`、`FEIJIPAN_ALLOW_WRITE=1`（写命令须逐次显式放行）、
`FEIJIPAN_WRITE_COOLDOWN_MIN`、`FEIJIPAN_DEV_VERSION`。

## 注意事项（重要）

服务端有风控，第三方客户端使用不当可能导致**账号被锁定**。以下纪律请务必遵守：

- **单 session 单客户端形态**：一个登录 token 只能在一个客户端形态里用。
  本 SDK 模拟 PC 网页端（devType=6），不要把同一 token 拿去 H5 / App
  等其他形态混用，也不要在多个设备/出口之间来回切换同一 session。
- **命中锁定立即停**：接口返回 `code=-2` 或锁定文案时 SDK 返回
  `ErrLocked` 并清除本地 token。此时应立即停止，不要自动重登、不要重试、
  不要换 uuid/IP 绕行，先去官方渠道确认账号状态。
- **少登录、固定 uuid**：持久化 `Session` 复用登录态，uuid 不要轮换。
  反复登录、密码试错都会加重账号风险。
- **新账号先养一养**：刚注册或刚重置密码的账号，先在官方网页端正常使用
  一段时间再用 SDK 写操作，或开启 `WithWriteCooldown(30*time.Minute)`。
- **克制频率**：保留默认请求间隔，不要并发轰炸、不要枚举扫描；
  搜索被限流（`ErrRateLimited`）立即停手。
- **容量口径**：`totalSize` 只是基础额度，赠送额度在 `contractSize` 等
  字段里，总容量请用 `Account.CapacityKB()`。
- 下载直链与分享链接都带签名/凭证性质，不要公开张贴。

## 未实现

扫码登录、踢设备、注册/找回密码、会员支付，以及 H5 端独有功能。
注册与找回涉及短信验证链，本 SDK 不提供。

## 测试

```bash
go vet ./... && go test ./...
```

全部离线（httptest 假服务端），不发真实请求。

## License

[MIT](LICENSE)

---

由 Muse ❤️
