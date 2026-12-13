package feijipan

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	vodSubAppID  = "1500033322"
	vodBucketID  = "9b5hmmeuqkg00qf"
	cosChunkSize = 4 << 20 // 前端 chunkSize=4194304
	cosPartPar   = 3       // COS SDK ChunkParallelLimit 默认 3
)

// UploadProgress 上传进度回调。Stage: "instant"（秒传）/"part"/"poll"/"done"。
type UploadProgress func(stage string, done, total int64)

// UploadResult 上传结果。
type UploadResult struct {
	FileID  int64 // 秒传时可能为 0（响应未带），刷新列表可核对
	Instant bool  // 是否秒传命中
	MD5     string
	Size    int64
}

// fileSizeKB 复刻前端：size>1024 ? size/1024 : 1，再 toFixed(0)。
func fileSizeKB(size int64) int64 {
	kb := 1.0
	if size > 1024 {
		kb = float64(size) / 1024
	}
	return int64(math.Round(kb))
}

// storageKeyFor 复刻前端 pathKey：storage/files/年/月/日/账号尾号/账号/毫秒.gz
func storageKeyFor(account int64, now time.Time) string {
	acct := idStr(account)
	last := ""
	if acct != "" {
		last = acct[len(acct)-1:]
	}
	return fmt.Sprintf("storage/files/%04d/%02d/%02d/%s/%s/%d.gz",
		now.Year(), int(now.Month()), now.Day(), last, acct, now.UnixMilli())
}

func callbackHeader(fileName string, userID int64, md5sum, pathKey string, sizeKB, folderID int64) string {
	inner, _ := json.Marshal(jobj{
		jf("fileName", fileName), jf("fileType", 1), jf("userId", userID), jf("md5", md5sum),
		jf("pathKey", pathKey), jf("fileSize", 1024*sizeKB), jf("folderId", idStr(folderID)), jf("fileId", ""),
	})
	outer, _ := json.Marshal(jobj{
		jf("callbackMode", "HTTP_ASYNC"), jf("callbackBody", string(inner)),
	})
	return base64.StdEncoding.EncodeToString(outer)
}

func hmacSHA1Hex(key, msg string) string {
	mac := hmac.New(sha1.New, []byte(key))
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// cosAuthorization 复刻 COS JS SDK v5 签名，仅签 host。
func cosAuthorization(secretID, secretKey, method, pathname, host string, query url.Values, now time.Time) string {
	start := now.Unix() - 1
	keyTime := fmt.Sprintf("%d;%d", start, start+900)
	signKey := hmacSHA1Hex(secretKey, keyTime)
	encode := func(s string) string {
		return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	obj2str := func(pairs [][2]string) string {
		sort.Slice(pairs, func(i, j int) bool { return strings.ToLower(pairs[i][0]) < strings.ToLower(pairs[j][0]) })
		parts := make([]string, 0, len(pairs))
		for _, pr := range pairs {
			parts = append(parts, encode(strings.ToLower(pr[0]))+"="+encode(pr[1]))
		}
		return strings.Join(parts, "&")
	}
	var qPairs [][2]string
	for k, vs := range query {
		for _, v := range vs {
			qPairs = append(qPairs, [2]string{k, v})
		}
	}
	httpString := strings.Join([]string{
		strings.ToLower(method), pathname, obj2str(qPairs),
		obj2str([][2]string{{"host", host}}), "",
	}, "\n")
	httpHash := sha1.Sum([]byte(httpString))
	stringToSign := strings.Join([]string{"sha1", keyTime, hex.EncodeToString(httpHash[:]), ""}, "\n")
	signature := hmacSHA1Hex(signKey, stringToSign)
	qList := make([]string, 0, len(qPairs))
	for _, pr := range qPairs {
		qList = append(qList, strings.ToLower(pr[0]))
	}
	sort.Strings(qList)
	return strings.Join([]string{
		"q-sign-algorithm=sha1",
		"q-ak=" + secretID,
		"q-sign-time=" + keyTime,
		"q-key-time=" + keyTime,
		"q-header-list=host",
		"q-url-param-list=" + strings.Join(qList, ";"),
		"q-signature=" + signature,
	}, "&")
}

type stsCred struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	Expiration      string
}

func parseUpToken(r *response) (instant bool, cred *stsCred, err error) {
	switch t := dig(r.JSON, "upToken").(type) {
	case json.Number:
		if t.String() == "-1" {
			return true, nil, nil
		}
	case string:
		if t == "-1" {
			return true, nil, nil
		}
	case map[string]any:
		cred = &stsCred{
			AccessKeyID:     asString(t["accessKeyId"]),
			SecretAccessKey: asString(t["secretAccessKey"]),
			SessionToken:    asString(t["sessionToken"]),
			Expiration:      asString(t["expiration"]),
		}
		if cred.AccessKeyID == "" || cred.SecretAccessKey == "" || cred.SessionToken == "" {
			return false, nil, errors.New("feijipan: upToken 对象缺 STS 字段")
		}
		return false, cred, nil
	}
	return false, nil, fmt.Errorf("feijipan: upToken 结构不认识，停下人工判断")
}

func mimeTypeOf(name string) string {
	t := mime.TypeByExtension(filepath.Ext(name))
	if i := strings.Index(t, ";"); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	return t
}

func (c *Client) cosRequest(ctx context.Context, cred *stsCred, method, key string, query url.Values, headers map[string]string, body []byte) (int, http.Header, []byte, error) {
	endpoint := strings.TrimRight(c.vodBase, "/")
	u := endpoint + "/" + key
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	host := ""
	if parsed, err := url.Parse(endpoint); err == nil {
		host = parsed.Host
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", cosAuthorization(cred.AccessKeyID, cred.SecretAccessKey, method, "/"+key, host, query, time.Now()))
	req.Header.Set("x-cos-security-token", cred.SessionToken)
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("sec-ch-ua", c.secChUA())
	req.Header.Set("sec-ch-ua-mobile", "?0")
	req.Header.Set("sec-ch-ua-platform", `"Windows"`)
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.ContentLength = int64(len(body))
	resp, err := c.roundTrip(c.cosHTTP, req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("feijipan: COS 请求失败（不重试）: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, resp.Header, raw, nil
}

func xmlTag(s, tag string) string {
	open, close := "<"+tag+">", "</"+tag+">"
	i := strings.Index(s, open)
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], close)
	if j < 0 {
		return ""
	}
	return s[i+len(open) : i+j]
}

// cosUpload 永远分片：查未完成分片 → initiate → part 并发 3 → complete。
// 每步单发不重试（官方有退避重试与备用域，SDK 克制不做，失败即返回）。
func (c *Client) cosUpload(ctx context.Context, cred *stsCred, storageKey, fileName string, ra io.ReaderAt, size int64, callback string, progress UploadProgress) error {
	key := vodBucketID + "/" + storageKey

	lq := url.Values{"uploads": {""}, "prefix": {key}}
	lstatus, _, _, err := c.cosRequest(ctx, cred, http.MethodGet, "", lq, nil, nil)
	if err != nil {
		return err
	}
	if lstatus < 200 || lstatus >= 300 {
		return fmt.Errorf("feijipan: COS 查未完成分片失败 HTTP %d，停下不重试", lstatus)
	}

	q := url.Values{"uploads": {""}}
	status, _, raw, err := c.cosRequest(ctx, cred, http.MethodPost, key, q,
		map[string]string{
			"x-amz-meta-callback": callback,
			"Cache-Control":       "",
			"Content-Type":        mimeTypeOf(fileName),
		}, nil)
	if err != nil {
		return err
	}
	uploadID := xmlTag(string(raw), "UploadId")
	if status < 200 || status >= 300 || uploadID == "" {
		return fmt.Errorf("feijipan: COS 分片初始化失败 HTTP %d，停下不重试", status)
	}

	nParts := int((size + cosChunkSize - 1) / cosChunkSize)
	if nParts < 1 {
		nParts = 1
	}
	etags := make([]string, nParts)
	errs := make([]error, nParts)
	sem := make(chan struct{}, cosPartPar)
	var wg sync.WaitGroup
	var doneMu sync.Mutex
	var doneBytes int64
	for i := 0; i < nParts; i++ {
		off := int64(i) * cosChunkSize
		n := int64(cosChunkSize)
		if off+n > size {
			n = size - off
		}
		chunk := make([]byte, n)
		if _, err := ra.ReadAt(chunk, off); err != nil && err != io.EOF {
			return fmt.Errorf("feijipan: 读分片 %d 失败: %w", i+1, err)
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, chunk []byte) {
			defer wg.Done()
			defer func() { <-sem }()
			pq := url.Values{"partNumber": {strconv.Itoa(idx + 1)}, "uploadId": {uploadID}}
			st, hdr, _, err := c.cosRequest(ctx, cred, http.MethodPut, key, pq, nil, chunk)
			if err != nil {
				errs[idx] = err
				return
			}
			etag := hdr.Get("ETag")
			if st < 200 || st >= 300 || etag == "" {
				errs[idx] = fmt.Errorf("feijipan: COS 分片 %d 失败 HTTP %d，停下不重试（未 abort）", idx+1, st)
				return
			}
			etags[idx] = etag
			if progress != nil {
				doneMu.Lock()
				doneBytes += int64(len(chunk))
				progress("part", doneBytes, size)
				doneMu.Unlock()
			}
		}(i, chunk)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}

	var parts strings.Builder
	for i := 0; i < nParts; i++ {
		fmt.Fprintf(&parts, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", i+1, etags[i])
	}
	complete := []byte("<CompleteMultipartUpload>" + parts.String() + "</CompleteMultipartUpload>")
	md5sum := md5.Sum(complete)
	cq := url.Values{"uploadId": {uploadID}}
	status, _, _, err = c.cosRequest(ctx, cred, http.MethodPost, key, cq,
		map[string]string{
			"Content-Type": "application/xml",
			"Content-MD5":  base64.StdEncoding.EncodeToString(md5sum[:]),
		}, complete)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("feijipan: COS 分片完成失败 HTTP %d，停下不重试", status)
	}
	return nil
}

// Upload 上传文件到 folderID。ra 须支持随机读（算 md5 + 分片）。
// 秒传命中时不直传不轮询。progress 可为 nil。
func (c *Client) Upload(ctx context.Context, folderID int64, fileName string, size int64, ra io.ReaderAt, progress UploadProgress) (*UploadResult, error) {
	if err := c.requireWriteGate(); err != nil {
		return nil, err
	}
	if err := c.requireToken(); err != nil {
		return nil, err
	}
	s := c.Session()
	if s.UserID == 0 || s.Account == 0 {
		return nil, errors.New("feijipan: session 缺 userId/account，先 Account")
	}
	if size <= 0 {
		return nil, errors.New("feijipan: 空文件前端直接拒绝，不上传")
	}
	sizeKB := fileSizeKB(size)
	if 1024*sizeKB >= 10737418240 {
		return nil, errors.New("feijipan: 当前文件上传限制10G（本地拦截，未发请求）")
	}
	h := md5.New()
	if _, err := io.Copy(h, io.NewSectionReader(ra, 0, size)); err != nil {
		return nil, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	pathKey := storageKeyFor(s.Account, time.Now())

	body := jobj{
		jf("fileName", fileName), jf("fileType", 1), jf("userId", s.UserID),
		jf("md5", sum), jf("pathKey", pathKey), jf("fileSize", strconv.FormatInt(sizeKB, 10)),
		jf("folderId", idStr(folderID)), jf("fileId", ""),
	}
	r, err := c.do(ctx, http.MethodPost, "/app/vod/getUpToken", nil, body)
	if err != nil {
		return nil, err
	}
	if err := requireOK(r); err != nil {
		return nil, err
	}
	instant, cred, err := parseUpToken(r)
	if err != nil {
		return nil, err
	}
	res := &UploadResult{Instant: instant, MD5: sum, Size: size}
	if instant {
		res.FileID = asInt64(dig(r.JSON, "map", "fileId"))
		if progress != nil {
			progress("instant", size, size)
		}
		return res, c.refreshAfterUpload(ctx, folderID)
	}
	callback := callbackHeader(fileName, s.UserID, sum, pathKey, sizeKB, folderID)
	if err := c.cosUpload(ctx, cred, pathKey, fileName, ra, size, callback, progress); err != nil {
		return nil, err
	}
	// 轮询 vod/results：2s（>=1GB 时 5s）、上限 200 次。
	poll := 2 * time.Second
	if sizeKB >= 1048576 {
		poll = 5 * time.Second
	}
	if c.gapMax == 0 {
		poll = 0 // 测试模式不等待
	}
	failCount := 0
	for i := 1; i <= 200; i++ {
		if poll > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(poll):
			}
		}
		rr, err := c.do(ctx, http.MethodGet, "/ws/vod/results", params{p("token", pathKey)}, nil)
		if err != nil {
			return nil, err
		}
		if progress != nil {
			progress("poll", int64(i), 200)
		}
		status := asInt64(dig(rr.JSON, "map", "status"))
		if status == 1 {
			res.FileID = asInt64(dig(rr.JSON, "map", "fileId"))
			if progress != nil {
				progress("done", size, size)
			}
			return res, c.refreshAfterUpload(ctx, folderID)
		}
		if status == -1 {
			failCount++
			if failCount >= 200 {
				return nil, errors.New("feijipan: vod/results status=-1 累计 200 次，判上传失败")
			}
		}
	}
	return nil, errors.New("feijipan: vod/results 轮询 200 次未完成，停下人工判断")
}

// UploadFile 上传本地文件。
func (c *Client) UploadFile(ctx context.Context, folderID int64, localPath string, progress UploadProgress) (*UploadResult, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return c.Upload(ctx, folderID, filepath.Base(localPath), st.Size(), f, progress)
}

func (c *Client) refreshAfterUpload(ctx context.Context, folderID int64) error {
	if !c.refresh {
		return nil
	}
	if c.uploadWait > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.uploadWait):
		}
	}
	if _, err := c.fetchFileList(ctx, folderID); err != nil {
		return err
	}
	c.gap()
	_, err := c.Account(ctx)
	return err
}
