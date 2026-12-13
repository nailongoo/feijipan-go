package feijipan

// ID 选型：fileId/folderId/shareId/userId/account 全部 int64。
// 服务端 JSON 数字（fileId 已到 7e10 量级），SDK 用 json.Number 解析不丢精度；
// 拼请求时按官方口径转字符串或数字（各端点不同，已在实现内处理）。

// Account 是 /app/user/account/map 的类型化视图。
// 容量口径：totalSize 只是基础额度，活动/合约赠送额度在 contractSize，
// 另有 vipSize/rewardSize；网页控制台显示的总容量为四者之和，
// 用 CapacityKB() 计算，不要只看 totalSize。
type Account struct {
	UserID         int64
	Account        int64
	TotalSizeKB    int64 // 基础额度
	ContractSizeKB int64 // 合约/活动赠送额度
	VipSizeKB      int64
	RewardSizeKB   int64
	UsedSizeKB     int64
	IsVip          int
	VipID          int64
	Raw            map[string]any // 完整原始 map（含未类型化字段）
}

// CapacityKB 是总容量上限（KB），与网页控制台显示一致。
func (a *Account) CapacityKB() int64 {
	return a.TotalSizeKB + a.ContractSizeKB + a.VipSizeKB + a.RewardSizeKB
}

// Info 是 /app/user/info/map 的类型化视图。
type Info struct {
	UserID   int64
	Account  int64
	UserName string
	IsVip    int
	Raw      map[string]any
}

// Device 是设备列表一条记录。不暴露 appToken（服务端会返回每条完整
// token，SDK 只用它标记 Current，绝不外泄）。
type Device struct {
	LogID      int64
	DevType    int
	DevModel   string
	DevVersion string
	AddTime    string
	Current    bool // 是否当前 session 的设备
	Raw        map[string]any
}

// File 是文件/文件夹条目。文件夹 FileType=2、FileID=0、Name 取 folderName；
// 文件 FileType=1。SizeKB 为服务端 KB 口径。
type File struct {
	FileID   int64
	FolderID int64
	Name     string
	FileType int
	SizeKB   int64
	AddTime  string
	UpdTime  string
	Raw      map[string]any
}

// IsFolder 报告条目是否为文件夹。
func (f File) IsFolder() bool { return f.FileType == 2 || (f.FileID == 0 && f.FolderID != 0) }

// ListResult 是一页列表。
type ListResult struct {
	Items     []File
	TotalPage int
}

// PathItem 是面包屑一层。
type PathItem struct {
	FolderID int64
	Name     string
	Raw      map[string]any
}

// Share 是一条分享记录。
type Share struct {
	ShareID  int64
	Status   int
	Term     int // 有效期天数
	ShareURL string
	Raw      map[string]any
}

func parseFile(m map[string]any) File {
	name := asString(m["fileName"])
	if name == "" {
		name = asString(m["folderName"])
	}
	return File{
		FileID:   asInt64(m["fileId"]),
		FolderID: asInt64(m["folderId"]),
		Name:     name,
		FileType: int(asInt64(m["fileType"])),
		SizeKB:   asInt64(m["fileSize"]),
		AddTime:  asString(m["addTime"]),
		UpdTime:  asString(m["updTime"]),
		Raw:      m,
	}
}

func parseList(r *response) ListResult {
	raw, _ := dig(r.JSON, "list").([]any)
	out := ListResult{TotalPage: int(asInt64(dig(r.JSON, "totalPage")))}
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out.Items = append(out.Items, parseFile(m))
		}
	}
	return out
}
