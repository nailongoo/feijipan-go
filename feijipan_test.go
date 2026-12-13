package feijipan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEncryptKnownVector(t *testing.T) {
	if got := encryptHex("12345|6789"); got != "daec8536f6698d32d22cfaed771169ca" {
		t.Fatalf("encryptHex = %s", got)
	}
	if got := encryptHex(""); len(got) != 32 {
		t.Fatalf("空串填充长度 = %d", len(got))
	}
}

func TestAxiosEncode(t *testing.T) {
	cases := map[string]string{
		"a b": "a+b", "a:b$c,d[e]": "a:b$c,d[e]",
		"中文": "%E4%B8%AD%E6%96%87", "a/b?c=d&e": "a%2Fb%3Fc%3Dd%26e",
	}
	for in, want := range cases {
		if got := axiosEncode(in); got != want {
			t.Errorf("axiosEncode(%q)=%q want %q", in, got, want)
		}
	}
}

// fakeAPI 记录请求并按路径回 canned 响应。
type fakeAPI struct {
	mu      sync.Mutex
	paths   []string
	queries map[string]string
	headers map[string]http.Header
	bodies  map[string][]byte
}

func (f *fakeAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		if f.queries == nil {
			f.queries = map[string]string{}
			f.headers = map[string]http.Header{}
			f.bodies = map[string][]byte{}
		}
		f.queries[r.Method+" "+r.URL.Path] = r.URL.RawQuery
		f.headers[r.Method+" "+r.URL.Path] = r.Header.Clone()
		f.bodies[r.Method+" "+r.URL.Path] = body
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ws/buy/vip/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[]}`)
		case "/ws/login":
			fmt.Fprint(w, `{"code":200,"msg":"成功","data":{"appToken":"tok-test"}}`)
		case "/app/user/account/map":
			fmt.Fprint(w, `{"code":200,"msg":"成功","map":{"userId":42,"account":1000000001,"totalSize":10485760,"usedSize":1}}`)
		case "/app/user/info/map":
			fmt.Fprint(w, `{"code":200,"msg":"成功","map":{"userId":42,"account":1000000001,"userName":"138****0000","isVip":0}}`)
		case "/app/user/notice/list", "/ws/activity/banner/info":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[],"map":{}}`)
		case "/app/record/search/path":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[]}`)
		case "/app/record/file/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","totalPage":1,"list":[{"folderId":555,"folderName":"test-folder","fileType":2},{"fileId":999,"folderId":555,"fileName":"hello.txt","fileType":1,"fileSize":1}]}`)
		case "/app/user/login/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[{"logId":1,"devType":6,"devModel":"chrome","devVersion":"158","addTime":"2026-01-01 00:00:00","appToken":"tok-test"}]}`)
		case "/app/file/folder/save":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[{"id":555,"path":"test-folder"}]}`)
		case "/app/share/url":
			fmt.Fprint(w, `{"code":200,"msg":"成功","shareUrl":"https://www.feijipan.com/d/abc123"}`)
		case "/app/record/share/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[],"totalPage":0}`)
		case "/app/record/recycle/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[],"totalPage":0}`)
		case "/app/record/search/list":
			if strings.Contains(r.URL.RawQuery, "ratelimit") {
				fmt.Fprint(w, `{"code":-1,"msg":"操作过于频繁"}`)
				return
			}
			fmt.Fprint(w, `{"code":200,"msg":"成功","totalPage":1,"list":[{"fileId":999,"fileName":"hello.txt","fileType":1,"fileSize":1}]}`)
		case "/ws/folder/download":
			fmt.Fprint(w, `{"code":200,"msg":"成功","list":[{"fileId":999,"folderId":555,"fileName":"hello.txt","fileSize":1}]}`)
		case "/ws/file/redirect":
			w.Header().Set("Location", "https://dl.example.com/file.gz?sign=abc")
			w.WriteHeader(http.StatusFound)
		default:
			fmt.Fprint(w, `{"code":200,"msg":"成功"}`)
		}
	})
}

func newTestClient(t *testing.T, f *fakeAPI) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	c := New(WithBaseURL(srv.URL), WithUUID("u-1"), WithRequestGap(0, 0),
		WithUploadRefreshDelay(0))
	return c, srv
}

func TestLoginWarmupAndHeaders(t *testing.T) {
	f := &fakeAPI{}
	c, _ := newTestClient(t, f)
	ctx := context.Background()
	if err := c.Login(ctx, "13800000000", "secret1", nil); err != nil {
		t.Fatal(err)
	}
	if !c.LoggedIn() || c.Session().UserID != 42 {
		t.Fatalf("登录态异常: %+v", c.Session())
	}
	// 预检在 login POST 之前、启动链齐全。
	joined := strings.Join(f.paths, ",")
	for _, want := range []string{
		"GET /ws/buy/vip/list", "OPTIONS /ws/login", "POST /ws/login",
		"GET /app/user/account/map", "GET /app/user/info/map",
		"GET /app/user/notice/list", "GET /ws/activity/banner/info",
		"GET /app/record/search/path", "GET /app/record/file/list",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺请求 %s，实际 %v", want, f.paths)
		}
	}
	if strings.Index(joined, "OPTIONS /ws/login") > strings.Index(joined, "POST /ws/login") {
		t.Error("预检应在 POST 之前")
	}
	// vip 预热手工序、无 appVersion。
	vipQ := f.queries["GET /ws/buy/vip/list"]
	if !strings.HasPrefix(vipQ, "extra=2&devType=6&") || strings.Contains(vipQ, "appVersion") {
		t.Errorf("vip 预热 query 异常: %s", vipQ)
	}
	// login 拦截器序、appToken 空串收尾、body 键序。
	loginQ := f.queries["POST /ws/login"]
	if !strings.HasPrefix(loginQ, "uuid=u-1&devType=6&") || !strings.HasSuffix(loginQ, "&appToken=") {
		t.Errorf("login query 序异常: %s", loginQ)
	}
	if got := string(f.bodies["POST /ws/login"]); got != `{"loginName":"13800000000","loginPwd":"secret1"}` {
		t.Errorf("login body 异常: %s", got)
	}
	// header 全表与三处同源。
	h := f.headers["POST /ws/login"]
	if !strings.Contains(h.Get("User-Agent"), "Chrome/158.0.0.0") ||
		h.Get("Sec-Ch-Ua") != `"Not-A.Brand";v="99", "Google Chrome";v="158", "Chromium";v="158"` ||
		h.Get("Content-Type") != "application/json" ||
		h.Get("Sec-Fetch-Site") != "same-site" || h.Get("Cookie") != "" {
		t.Errorf("header 异常: %v", h)
	}
	pre := f.headers["OPTIONS /ws/login"]
	if pre.Get("Access-Control-Request-Method") != "POST" ||
		pre.Get("Access-Control-Request-Headers") != "content-type" ||
		pre.Get("Accept") != "*/*" || pre.Get("Sec-Ch-Ua") != "" {
		t.Errorf("预检头异常: %v", pre)
	}
}

func TestOpsFlow(t *testing.T) {
	f := &fakeAPI{}
	c, _ := newTestClient(t, f)
	ctx := context.Background()
	c.Restore(Session{UUID: "u-1", AppToken: "tok-test", UserID: 42, Account: 1000000001})

	id, err := c.Mkdir(ctx, 0, "test-folder")
	if err != nil || id != 555 {
		t.Fatalf("mkdir id=%d err=%v", id, err)
	}
	if got := string(f.bodies["POST /app/file/folder/save"]); got != `{"folderId":"0","folderName":"test-folder","folderDesc":""}` {
		t.Errorf("mkdir body: %s", got)
	}
	link, err := c.Share(ctx, 999, nil)
	if err != nil || link == "" {
		t.Fatalf("share %q %v", link, err)
	}
	var shareBody map[string]any
	_ = json.Unmarshal(f.bodies["POST /app/share/url"], &shareBody)
	if shareBody["term"] != float64(7) || shareBody["code"] != "" || shareBody["fileIds"] != "999" {
		t.Errorf("share body: %v", shareBody)
	}
	if err := c.Unshare(ctx, 123); err != nil {
		t.Fatal(err)
	}
	if err := c.RenameFile(ctx, 999, "hello2.txt", ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Move(ctx, 555, []int64{999}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, 999); err != nil {
		t.Fatal(err)
	}
	if err := c.Resume(ctx, 999); err != nil {
		t.Fatal(err)
	}
	if err := c.Purge(ctx, 999); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFolder(ctx, 555); err != nil {
		t.Fatal(err)
	}
	res, err := c.Search(ctx, "hello", 0)
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("search %+v %v", res, err)
	}
	if _, err := c.Search(ctx, "ratelimit", 0); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("search 限流应 ErrRateLimited: %v", err)
	}
	devs, err := c.Devices(ctx)
	if err != nil || len(devs) != 1 || !devs[0].Current {
		t.Fatalf("devices %+v %v", devs, err)
	}
	if _, leaked := devs[0].Raw["appToken"]; leaked {
		t.Error("Device.Raw 不应含 appToken")
	}
	items, err := c.FolderDownload(ctx, 555)
	if err != nil || len(items) != 1 {
		t.Fatalf("folderdl %+v %v", items, err)
	}
	dl, err := c.DownloadLink(ctx, 999)
	if err != nil || !strings.HasPrefix(dl, "https://dl.example.com/") {
		t.Fatalf("dllink %q %v", dl, err)
	}
	nav := f.headers["GET /ws/file/redirect"]
	if nav.Get("Sec-Fetch-Dest") != "iframe" || nav.Get("Origin") != "" ||
		nav.Get("Upgrade-Insecure-Requests") != "1" {
		t.Errorf("导航头异常: %v", nav)
	}
}

func TestLockedClearsToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":-2,"msg":"账号已被锁定,请联系客服"}`)
	}))
	defer srv.Close()
	c := New(WithBaseURL(srv.URL), WithRequestGap(0, 0))
	c.Restore(Session{UUID: "u-1", AppToken: "tok"})
	_, err := c.List(context.Background(), 0)
	if !errors.Is(err, ErrLocked) {
		t.Fatalf("应 ErrLocked: %v", err)
	}
	if c.LoggedIn() {
		t.Error("code=-2 后应清 token")
	}
}

func TestWriteCooldownGate(t *testing.T) {
	f := &fakeAPI{}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	c := New(WithBaseURL(srv.URL), WithRequestGap(0, 0), WithWriteCooldown(30*time.Minute))
	c.Restore(Session{UUID: "u-1", AppToken: "tok", LoginAt: time.Now()})
	if _, err := c.Mkdir(context.Background(), 0, "x"); !errors.Is(err, ErrWriteCooldown) {
		t.Fatalf("应冷却拦截: %v", err)
	}
	if len(f.paths) != 0 {
		t.Error("冷却拦截不应发请求")
	}
}

func TestUploadInstantAndCOS(t *testing.T) {
	data := []byte("hello feijipan sdk\n")
	// 秒传。
	instantSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/vod/getUpToken":
			if r.Method == http.MethodOptions {
				return
			}
			fmt.Fprint(w, `{"code":200,"msg":"成功","upToken":-1,"map":{"fileId":777}}`)
		case "/app/record/file/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","totalPage":1,"list":[]}`)
		case "/app/user/account/map":
			fmt.Fprint(w, `{"code":200,"msg":"成功","map":{"userId":42,"account":1000000001}}`)
		}
	}))
	defer instantSrv.Close()
	c := New(WithBaseURL(instantSrv.URL), WithRequestGap(0, 0), WithUploadRefreshDelay(0))
	c.Restore(Session{UUID: "u-1", AppToken: "tok", UserID: 42, Account: 1000000001})
	res, err := c.Upload(context.Background(), 555, "hello.txt", int64(len(data)), bytes.NewReader(data), nil)
	if err != nil || !res.Instant || res.FileID != 777 {
		t.Fatalf("秒传 %+v %v", res, err)
	}

	// COS 直传。
	var cosSteps []string
	var mu sync.Mutex
	cosSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && q.Has("uploads"):
			cosSteps = append(cosSteps, "list")
			fmt.Fprint(w, `<ListMultipartUploadsResult></ListMultipartUploadsResult>`)
		case r.Method == http.MethodPost && q.Has("uploads"):
			cosSteps = append(cosSteps, "initiate")
			if r.Header.Get("x-amz-meta-callback") == "" {
				t.Error("initiate 应带 callback 头")
			}
			fmt.Fprint(w, `<InitiateMultipartUploadResult><UploadId>up-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut:
			cosSteps = append(cosSteps, "part")
			w.Header().Set("ETag", `"etag-1"`)
		case r.Method == http.MethodPost && q.Has("uploadId"):
			cosSteps = append(cosSteps, "complete")
			if r.Header.Get("Content-MD5") == "" {
				t.Error("complete 应带 Content-MD5")
			}
		}
	}))
	defer cosSrv.Close()
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/vod/getUpToken":
			if r.Method == http.MethodOptions {
				return
			}
			fmt.Fprint(w, `{"code":200,"msg":"成功","upToken":{"accessKeyId":"ak","secretAccessKey":"sk","sessionToken":"st","expiration":"2026-01-01T00:00:00+08:00"}}`)
		case "/ws/vod/results":
			fmt.Fprint(w, `{"code":200,"msg":"成功","map":{"status":1,"fileId":888}}`)
		case "/app/record/file/list":
			fmt.Fprint(w, `{"code":200,"msg":"成功","totalPage":1,"list":[]}`)
		case "/app/user/account/map":
			fmt.Fprint(w, `{"code":200,"msg":"成功","map":{"userId":42,"account":1000000001}}`)
		}
	}))
	defer apiSrv.Close()
	c2 := New(WithBaseURL(apiSrv.URL), WithVODBaseURL(cosSrv.URL),
		WithRequestGap(0, 0), WithUploadRefreshDelay(0))
	c2.Restore(Session{UUID: "u-1", AppToken: "tok", UserID: 42, Account: 1000000001})
	res, err = c2.Upload(context.Background(), 555, "hello.txt", int64(len(data)), bytes.NewReader(data), nil)
	if err != nil || res.Instant || res.FileID != 888 {
		t.Fatalf("直传 %+v %v", res, err)
	}
	if strings.Join(cosSteps, ",") != "list,initiate,part,complete" {
		t.Errorf("COS 步骤: %v", cosSteps)
	}
}
