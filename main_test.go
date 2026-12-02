package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	testUser = "admin"
	testPass = "test-pass-123"
)

func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	workDir := t.TempDir()
	s := &server{
		username:       testUser,
		password:       testPass,
		workDir:        workDir,
		maxUpload:      1 << 20,
		maxOutput:      1 << 20,
		defaultTimeout: 10 * time.Second,
		started:        time.Now(),
		hostname:       "test-host",
	}
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	ts.Client().Timeout = 20 * time.Second
	return ts, workDir
}

func doRequest(t *testing.T, ts *httptest.Server, method, path string, body io.Reader, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, body)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	return res
}

func basicAuth(user, pass string) map[string]string {
	credential := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
	return map[string]string{"Authorization": "Basic " + credential}
}

func authHeaders(extra map[string]string) map[string]string {
	headers := basicAuth(testUser, testPass)
	for key, value := range extra {
		headers[key] = value
	}
	return headers
}

func readJSON(t *testing.T, res *http.Response, out any) {
	t.Helper()
	defer res.Body.Close()
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		t.Fatalf("解析 JSON 失败: %v", err)
	}
}

func TestBasicAuth(t *testing.T) {
	ts, _ := newTestServer(t)

	cases := []struct {
		name    string
		headers map[string]string
		status  int
	}{
		{"no credentials", nil, http.StatusUnauthorized},
		{"wrong user", basicAuth("nobody", testPass), http.StatusUnauthorized},
		{"wrong password", basicAuth(testUser, "wrong"), http.StatusUnauthorized},
		{"empty password", basicAuth(testUser, ""), http.StatusUnauthorized},
		{"correct", basicAuth(testUser, testPass), http.StatusOK},
		{"old token header rejected", map[string]string{"X-Auth-Token": testPass}, http.StatusUnauthorized},
		{"malformed authorization", map[string]string{"Authorization": "Bearer " + testPass}, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := doRequest(t, ts, http.MethodGet, "/api/ls?path=.", nil, tc.headers)
			defer res.Body.Close()
			if res.StatusCode != tc.status {
				t.Fatalf("状态码 = %d，期望 %d", res.StatusCode, tc.status)
			}
			if tc.status == http.StatusUnauthorized {
				if got := res.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Basic ") {
					t.Fatalf("WWW-Authenticate = %q", got)
				}
			}
		})
	}
}

func TestHealth(t *testing.T) {
	ts, _ := newTestServer(t)

	res := doRequest(t, ts, http.MethodGet, "/api/health", nil, nil)
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无认证健康检查状态码 = %d，期望 401", res.StatusCode)
	}

	res = doRequest(t, ts, http.MethodGet, "/api/health", nil, authHeaders(nil))
	var health map[string]any
	readJSON(t, res, &health)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("状态码 = %d", res.StatusCode)
	}
	if health["status"] != "ok" || health["version"] != version {
		t.Fatalf("意外的健康检查响应: %#v", health)
	}
	if health["os"] != runtime.GOOS {
		t.Fatalf("os = %v，期望 %s", health["os"], runtime.GOOS)
	}
}

func TestDocsMarkdown(t *testing.T) {
	ts, _ := newTestServer(t)

	for _, path := range []string{"/", "/index.md", "/README.md"} {
		res := doRequest(t, ts, http.MethodGet, path, nil, nil)
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s 状态码 = %d", path, res.StatusCode)
		}
		if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "text/markdown") {
			t.Fatalf("%s Content-Type = %q", path, ct)
		}
		text := string(body)
		base := "https://" + strings.TrimPrefix(ts.URL, "http://")
		for _, want := range []string{
			"# winremote",
			"HTTP Basic",
			"/api/exec",
			"/api/upload",
			"curl -k -sS -u \"$AUTH\"",
			base,
			`AUTH="admin:`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s 文档缺少 %q", path, want)
			}
		}
		for _, placeholder := range []string{"{{base}}", "{{user}}"} {
			if strings.Contains(text, placeholder) {
				t.Errorf("%s 文档残留占位符 %q", path, placeholder)
			}
		}
	}
}

func TestDocsMethodNotAllowed(t *testing.T) {
	ts, _ := newTestServer(t)
	res := doRequest(t, ts, http.MethodPost, "/", nil, nil)
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("状态码 = %d", res.StatusCode)
	}
}

func TestNotFound(t *testing.T) {
	ts, _ := newTestServer(t)
	for _, path := range []string{"/nope", "/favicon.ico"} {
		res := doRequest(t, ts, http.MethodGet, path, nil, nil)
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s 状态码 = %d", path, res.StatusCode)
		}
	}
}

func TestExecEcho(t *testing.T) {
	ts, _ := newTestServer(t)
	body := strings.NewReader(`{"command":"echo hello-winremote","timeout":10}`)
	res := doRequest(t, ts, http.MethodPost, "/api/exec", body,
		authHeaders(map[string]string{"Content-Type": "application/json"}))
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("状态码 = %d, body = %s", res.StatusCode, raw)
	}
	var out execResponse
	readJSON(t, res, &out)
	if out.ExitCode != 0 {
		t.Fatalf("exit_code = %d, error = %q, stderr = %q", out.ExitCode, out.Error, out.Stderr)
	}
	if !strings.Contains(out.Stdout, "hello-winremote") {
		t.Fatalf("stdout = %q", out.Stdout)
	}
	if out.Shell != defaultShell() {
		t.Fatalf("shell = %q，期望 %q", out.Shell, defaultShell())
	}
	if out.Cwd != "" && !filepath.IsAbs(out.Cwd) {
		t.Fatalf("cwd = %q 不是绝对路径", out.Cwd)
	}
}

func TestExecExitCode(t *testing.T) {
	ts, _ := newTestServer(t)
	command := "exit 3"
	if runtime.GOOS == "windows" {
		command = "exit /b 3"
	}
	payload, _ := json.Marshal(execRequest{Command: command})
	res := doRequest(t, ts, http.MethodPost, "/api/exec", bytes.NewReader(payload),
		authHeaders(map[string]string{"Content-Type": "application/json"}))
	var out execResponse
	readJSON(t, res, &out)
	if out.ExitCode != 3 {
		t.Fatalf("exit_code = %d, error = %q", out.ExitCode, out.Error)
	}
	if out.TimedOut {
		t.Fatal("不应标记为超时")
	}
}

func TestExecForm(t *testing.T) {
	ts, _ := newTestServer(t)
	form := url.Values{}
	form.Set("command", "echo form-ok")
	form.Set("shell", defaultShell())
	res := doRequest(t, ts, http.MethodPost, "/api/exec", strings.NewReader(form.Encode()),
		authHeaders(map[string]string{"Content-Type": "application/x-www-form-urlencoded"}))
	var out execResponse
	readJSON(t, res, &out)
	if out.ExitCode != 0 || !strings.Contains(out.Stdout, "form-ok") {
		t.Fatalf("意外响应: %#v", out)
	}
}

func TestExecInvalid(t *testing.T) {
	ts, _ := newTestServer(t)

	res := doRequest(t, ts, http.MethodPost, "/api/exec", strings.NewReader(`{"command":""}`),
		authHeaders(map[string]string{"Content-Type": "application/json"}))
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("空命令状态码 = %d", res.StatusCode)
	}

	res = doRequest(t, ts, http.MethodPost, "/api/exec", strings.NewReader(`{"command":"echo hi","shell":"definitely-not-a-shell"}`),
		authHeaders(map[string]string{"Content-Type": "application/json"}))
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("未知 shell 状态码 = %d", res.StatusCode)
	}
}

func TestExecTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过超时测试")
	}
	ts, _ := newTestServer(t)
	command := "sleep 5"
	if runtime.GOOS == "windows" {
		command = "ping -n 6 127.0.0.1 >NUL"
	}
	payload, _ := json.Marshal(execRequest{Command: command, Timeout: 1})
	res := doRequest(t, ts, http.MethodPost, "/api/exec", bytes.NewReader(payload),
		authHeaders(map[string]string{"Content-Type": "application/json"}))
	var out execResponse
	readJSON(t, res, &out)
	if !out.TimedOut {
		t.Fatalf("timed_out = false, exit_code = %d, error = %q", out.ExitCode, out.Error)
	}
	if out.ExitCode != -1 {
		t.Fatalf("超时 exit_code = %d，期望 -1", out.ExitCode)
	}
}

func TestPowershellExitCode(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("仅在 Windows 上测试 PowerShell")
	}
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		t.Skip("未安装 powershell.exe")
	}
	ts, _ := newTestServer(t)

	cases := []struct {
		command string
		want    int
	}{
		{"cmd /c exit 7", 7},
		{"Write-Output ps-ok", 0},
		{"exit 5", 5},
		{"Get-Item C:\\winremote-definitely-not-exist", 1},
	}
	for _, tc := range cases {
		payload, _ := json.Marshal(execRequest{Command: tc.command, Shell: "powershell", Timeout: 20})
		res := doRequest(t, ts, http.MethodPost, "/api/exec", bytes.NewReader(payload),
			authHeaders(map[string]string{"Content-Type": "application/json"}))
		var out execResponse
		readJSON(t, res, &out)
		if out.ExitCode != tc.want {
			t.Errorf("%q: exit_code = %d，期望 %d (stderr=%q error=%q)",
				tc.command, out.ExitCode, tc.want, out.Stderr, out.Error)
		}
	}
}

func TestEncodeOutput(t *testing.T) {
	text, b64 := encodeOutput([]byte("hello"), false)
	if text != "hello" || b64 != "" {
		t.Fatalf("UTF-8 输出被错误处理: %q %q", text, b64)
	}

	// GBK 编码的“中文”不是合法 UTF-8，应附带 base64。
	gbk := []byte{0xd6, 0xd0, 0xce, 0xc4}
	text, b64 = encodeOutput(gbk, false)
	if text == "" || b64 == "" {
		t.Fatalf("非 UTF-8 输出应同时返回文本和 base64: %q %q", text, b64)
	}
	if _, base64Text := encodeOutput(gbk, true); base64Text == "" {
		t.Fatal("base64=true 时应返回 base64")
	}
}

func TestUploadAndDownload(t *testing.T) {
	ts, root := newTestServer(t)
	content := []byte("hello upload \xe4\xb8\xad\xe6\x96\x87")

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	res := doRequest(t, ts, http.MethodPost, "/api/upload?dir=sub", &buf,
		authHeaders(map[string]string{"Content-Type": writer.FormDataContentType()}))
	var uploaded struct {
		Dir   string      `json:"dir"`
		Files []savedFile `json:"files"`
	}
	readJSON(t, res, &uploaded)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("上传状态码 = %d", res.StatusCode)
	}
	if len(uploaded.Files) != 1 || uploaded.Files[0].Name != "hello.txt" {
		t.Fatalf("意外的上传响应: %#v", uploaded)
	}
	if uploaded.Files[0].Size != int64(len(content)) || uploaded.Files[0].SHA256 == "" {
		t.Fatalf("文件信息不正确: %#v", uploaded.Files[0])
	}

	onDisk, err := os.ReadFile(filepath.Join(root, "sub", "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, content) {
		t.Fatalf("落盘内容不一致: %q", onDisk)
	}

	res = doRequest(t, ts, http.MethodGet, "/api/download?path="+url.QueryEscape("sub/hello.txt"), nil, authHeaders(nil))
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("下载状态码 = %d", res.StatusCode)
	}
	downloaded, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(downloaded, content) {
		t.Fatalf("下载内容不一致: %q", downloaded)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.Contains(cd, "hello.txt") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if res.Header.Get("Content-Length") == "" {
		t.Fatal("缺少 Content-Length")
	}
}

func TestUploadRawBody(t *testing.T) {
	ts, root := newTestServer(t)
	res := doRequest(t, ts, http.MethodPost, "/api/upload?dir=.&name=raw.bin", strings.NewReader("raw-body-data"),
		authHeaders(map[string]string{"Content-Type": "application/octet-stream"}))
	var uploaded struct {
		Files []savedFile `json:"files"`
	}
	readJSON(t, res, &uploaded)
	if res.StatusCode != http.StatusOK || len(uploaded.Files) != 1 {
		t.Fatalf("状态码 = %d, 响应 = %#v", res.StatusCode, uploaded)
	}
	data, err := os.ReadFile(filepath.Join(root, "raw.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "raw-body-data" {
		t.Fatalf("内容 = %q", data)
	}

	// 原始请求体缺少 name 时应拒绝。
	res = doRequest(t, ts, http.MethodPost, "/api/upload?dir=.", strings.NewReader("x"),
		authHeaders(map[string]string{"Content-Type": "application/octet-stream"}))
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("缺少 name 状态码 = %d", res.StatusCode)
	}
}

func TestUploadNoOverwrite(t *testing.T) {
	ts, root := newTestServer(t)
	first := doRequest(t, ts, http.MethodPost, "/api/upload?dir=.&name=exists.txt&overwrite=0", strings.NewReader("one"),
		authHeaders(map[string]string{"Content-Type": "application/octet-stream"}))
	first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("首次上传状态码 = %d", first.StatusCode)
	}
	second := doRequest(t, ts, http.MethodPost, "/api/upload?dir=.&name=exists.txt&overwrite=0", strings.NewReader("two"),
		authHeaders(map[string]string{"Content-Type": "application/octet-stream"}))
	second.Body.Close()
	if second.StatusCode != http.StatusConflict {
		t.Fatalf("重复上传状态码 = %d，期望 409", second.StatusCode)
	}
	data, err := os.ReadFile(filepath.Join(root, "exists.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "one" {
		t.Fatalf("原文件被改写: %q", data)
	}
}

func TestLS(t *testing.T) {
	ts, root := newTestServer(t)
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir1"), 0o755); err != nil {
		t.Fatal(err)
	}

	res := doRequest(t, ts, http.MethodGet, "/api/ls?path=.", nil, authHeaders(nil))
	var listing struct {
		Path      string      `json:"path"`
		Parent    string      `json:"parent"`
		Count     int         `json:"count"`
		Truncated bool        `json:"truncated"`
		Entries   []fileEntry `json:"entries"`
	}
	readJSON(t, res, &listing)
	if listing.Path == "" || listing.Count != 2 || len(listing.Entries) != 2 {
		t.Fatalf("意外的目录列表: %#v", listing)
	}
	found := false
	for _, entry := range listing.Entries {
		if entry.Name == "a.txt" && !entry.IsDir && entry.Size == 5 {
			found = true
		}
	}
	if !found {
		t.Fatalf("未找到 a.txt: %#v", listing.Entries)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	ts, _ := newTestServer(t)
	res := doRequest(t, ts, http.MethodPost, "/api/ls", nil, authHeaders(nil))
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("状态码 = %d", res.StatusCode)
	}
	if allow := res.Header.Get("Allow"); !strings.Contains(allow, "GET") {
		t.Fatalf("Allow = %q", allow)
	}
}

func TestResolvePathRelativeToWorkDir(t *testing.T) {
	workDir := t.TempDir()
	s := &server{workDir: workDir}
	got, err := s.resolvePath("a/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(workDir, "a", "b.txt")
	if got != want {
		t.Fatalf("resolvePath = %q，期望 %q", got, want)
	}

	got, err = s.resolvePath("../x")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(workDir), "x"); got != want {
		t.Fatalf("resolvePath(../x) = %q，期望 %q", got, want)
	}
}

func TestValidateUsername(t *testing.T) {
	for _, valid := range []string{"admin", "ops.user_1", "a-b@c"} {
		if err := validateUsername(valid); err != nil {
			t.Errorf("%q 应合法: %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "a:b", "a b", "a`b", "a/b", strings.Repeat("a", 65)} {
		if err := validateUsername(invalid); err == nil {
			t.Errorf("%q 应被拒绝", invalid)
		}
	}
}

func TestAgentPrompt(t *testing.T) {
	s := &server{username: "admin", password: "0123abcd"}
	base := "https://192.168.1.23:8443"

	prompt := agentPrompt(base, s, true)
	want := `请通过阅读 curl -k -sS -u "admin:0123abcd" https://192.168.1.23:8443/ 来操作这台机器`
	if prompt != want {
		t.Fatalf("自签名提示词 = %q\n期望 = %q", prompt, want)
	}
	if strings.Contains(prompt, "\n") {
		t.Errorf("提示词应为单行: %q", prompt)
	}

	prompt = agentPrompt(base, s, false)
	if strings.Contains(prompt, "-k") {
		t.Fatalf("自定义证书的提示词不应带 -k: %q", prompt)
	}
}

func TestLogOperation(t *testing.T) {
	oldOutput := log.Writer()
	oldFlags := log.Flags()
	defer func() {
		log.SetOutput(oldOutput)
		log.SetFlags(oldFlags)
	}()

	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(log.Ltime)

	req := httptest.NewRequest(http.MethodPost, "/api/upload", nil)
	req.RemoteAddr = "192.168.1.23:54321"
	logOperation(req, "upload", "C:\\share\\inbox\\a.txt")

	line := strings.TrimSpace(buf.String())
	parts := strings.SplitN(line, " ", 4)
	if len(parts) != 4 {
		t.Fatalf("日志格式 = %q，期望：时间 IP 动作 详情", line)
	}
	if parts[1] != "192.168.1.23" || parts[2] != "upload" || parts[3] != "C:\\share\\inbox\\a.txt" {
		t.Fatalf("日志内容 = %q", line)
	}
	if _, err := time.Parse("15:04:05", parts[0]); err != nil {
		t.Fatalf("日志时间 = %q: %v", parts[0], err)
	}

	buf.Reset()
	logOperation(req, "exec", "echo one\necho two")
	if strings.Contains(strings.TrimSpace(buf.String()), "\n") {
		t.Fatalf("多行命令未压成一行: %q", buf.String())
	}
}

func TestAdvertisedURLsExplicit(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8443":   "https://127.0.0.1:8443",
		"localhost:9000":   "https://localhost:9000",
		"192.168.1.5:8443": "https://192.168.1.5:8443",
		"[::1]:9000":       "https://[::1]:9000",
	}
	for input, want := range cases {
		urls := advertisedURLs(input)
		if len(urls) != 1 || urls[0] != want {
			t.Errorf("advertisedURLs(%q) = %v，期望 [%q]", input, urls, want)
		}
	}
}

func TestAdvertisedURLsAllInterfaces(t *testing.T) {
	for _, input := range []string{":8443", "0.0.0.0:8443", "[::]:8443"} {
		for _, u := range advertisedURLs(input) {
			if strings.Contains(u, "127.0.0.1") {
				t.Errorf("advertisedURLs(%q) 不应返回回环地址: %s", input, u)
			}
			if !strings.HasPrefix(u, "https://") || !strings.HasSuffix(u, ":8443") {
				t.Errorf("advertisedURLs(%q) 地址不正确: %s", input, u)
			}
		}
	}
}

func TestPrimaryBase(t *testing.T) {
	if got := primaryBase([]string{"https://10.0.0.2:8443"}, ":8443"); got != "https://10.0.0.2:8443" {
		t.Fatalf("primaryBase 使用了错误地址: %q", got)
	}
	if got := primaryBase(nil, ":8443"); got != "https://<服务器IP>:8443" {
		t.Fatalf("无网卡地址时的占位 URL = %q", got)
	}
}

func TestSelfSignedCertificate(t *testing.T) {
	cert, err := generateSelfSignedCertificate([]string{"localhost", "127.0.0.1", "example.local"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		t.Fatal("证书或私钥为空")
	}

	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.Subject.CommonName != "winremote" {
		t.Fatalf("CommonName = %q", leaf.Subject.CommonName)
	}
	if len(leaf.IPAddresses) != 1 || leaf.IPAddresses[0].String() != "127.0.0.1" {
		t.Fatalf("IP SAN = %v", leaf.IPAddresses)
	}
	dns := map[string]bool{}
	for _, name := range leaf.DNSNames {
		dns[name] = true
	}
	if !dns["localhost"] || !dns["example.local"] {
		t.Fatalf("DNS SAN = %v", leaf.DNSNames)
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		t.Fatalf("证书有效期不正确: %v - %v", leaf.NotBefore, leaf.NotAfter)
	}
}

func TestBuildTLSConfig(t *testing.T) {
	cfg, selfSigned, err := buildTLSConfig("", "")
	if err != nil {
		t.Fatal(err)
	}
	if !selfSigned || cfg.MinVersion != tls.VersionTLS12 || len(cfg.Certificates) != 1 {
		t.Fatalf("默认 TLS 配置不正确: selfSigned=%v minVersion=%x certs=%d",
			selfSigned, cfg.MinVersion, len(cfg.Certificates))
	}

	if _, _, err := buildTLSConfig("only-cert.pem", ""); err == nil {
		t.Fatal("只提供 -cert 时应报错")
	}
}

func TestRandomHex(t *testing.T) {
	value, err := randomHex(4)
	if err != nil {
		t.Fatal(err)
	}
	if len(value) != 8 {
		t.Fatalf("随机密码长度 = %d，期望 8: %q", len(value), value)
	}
	if _, err := hex.DecodeString(value); err != nil {
		t.Fatalf("随机密码不是 hex: %q", value)
	}
}

func TestResolveCredentials(t *testing.T) {
	t.Setenv("WINREMOTE_USER", "")
	t.Setenv("WINREMOTE_PASSWORD", "")
	user, pass, generated := resolveCredentials("admin", "")
	if user != "admin" || !generated || len(pass) != 8 {
		t.Fatalf("默认凭据 = (%q, %q, %v)，期望 admin + 8 位随机密码", user, pass, generated)
	}
	if _, err := hex.DecodeString(pass); err != nil {
		t.Fatalf("随机密码不是 hex: %q", pass)
	}

	t.Setenv("WINREMOTE_USER", "ops")
	t.Setenv("WINREMOTE_PASSWORD", "env-password")
	user, pass, generated = resolveCredentials("admin", "")
	if user != "ops" || pass != "env-password" || generated {
		t.Fatalf("环境变量凭据 = (%q, %q, %v)", user, pass, generated)
	}
}
