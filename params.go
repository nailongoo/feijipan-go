package feijipan

import (
	"bytes"
	"crypto/aes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// encryptKey 为官方前端写死的 AES key（主包模块 86686），公开于前端 bundle。
var encryptKey = []byte("dingHao-disk-app")

// encryptHex = AES-128-ECB/PKCS7，输出小写 hex，与前端 encrypt() 一致。
// timestamp/downloadId/auth 全部用它。
func encryptHex(plaintext string) string {
	block, err := aes.NewCipher(encryptKey)
	if err != nil {
		panic(err)
	}
	data := []byte(plaintext)
	pad := aes.BlockSize - len(data)%aes.BlockSize
	for i := 0; i < pad; i++ {
		data = append(data, byte(pad))
	}
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += aes.BlockSize {
		block.Encrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
	}
	return hex.EncodeToString(out)
}

func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ---- 有序 query 参数（拦截器插入序 + axios 编码）----

type param struct {
	key, val string
	skip     bool // 对应 JS null/undefined，整项不发送；空串不 skip
}

type params []param

func p(key, val string) param { return param{key: key, val: val} }

// set 按 JS 对象展开语义：键已存在覆盖值、位置不变，否则追加。
func (ps *params) set(key, val string) {
	for i := range *ps {
		if (*ps)[i].key == key {
			(*ps)[i].val = val
			(*ps)[i].skip = false
			return
		}
	}
	*ps = append(*ps, param{key: key, val: val})
}

// axiosEncode 复刻 axios 0.26.1 buildURL 编码：encodeURIComponent 后
// 反转义 : $ , [ ]，空格变 +。
func axiosEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-' || c == '_' || c == '.' || c == '!' || c == '~' ||
				c == '*' || c == '\'' || c == '(' || c == ')',
			c == ':' || c == '$' || c == ',' || c == '[' || c == ']':
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (ps params) encode() string {
	parts := make([]string, 0, len(ps))
	for _, kv := range ps {
		if kv.skip {
			continue
		}
		parts = append(parts, axiosEncode(kv.key)+"="+axiosEncode(kv.val))
	}
	return strings.Join(parts, "&")
}

// rawEncode 手工拼参通道（vip 预热/iframe 下载）：不做 URL 编码。
func (ps params) rawEncode() string {
	parts := make([]string, 0, len(ps))
	for _, kv := range ps {
		parts = append(parts, kv.key+"="+kv.val)
	}
	return strings.Join(parts, "&")
}

// ---- 有序 JSON body（官方字面量序，Go map 是字母序不能用）----

type jfield struct {
	key string
	val any
}

type jobj []jfield

func jf(key string, val any) jfield { return jfield{key: key, val: val} }

func (o jobj) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(f.key)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(f.val)
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// ---- 响应字段提取（JSON 用 UseNumber 解析，ID 不丢精度）----

func dig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		n, _ := t.Int64()
		return n
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	case int64:
		return t
	case int:
		return int64(t)
	}
	return 0
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", t)
	}
}

func idStr(id int64) string { return strconv.FormatInt(id, 10) }
