package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxExecBody = 1 << 20 // 1 MiB，命令 + 环境变量请求体上限

type execRequest struct {
	Command string   `json:"command"`
	Shell   string   `json:"shell"`
	Cwd     string   `json:"cwd"`
	Timeout int      `json:"timeout"` // 秒；0 表示使用服务端默认值
	Env     []string `json:"env"`     // 形如 ["FOO=bar"]
	Base64  bool     `json:"base64"`  // 为 true 时输出只返回 base64 字段
}

type execResponse struct {
	Command      string `json:"command"`
	Shell        string `json:"shell"`
	Cwd          string `json:"cwd"`
	ExitCode     int    `json:"exit_code"`
	Stdout       string `json:"stdout"`
	StdoutBase64 string `json:"stdout_base64,omitempty"`
	Stderr       string `json:"stderr"`
	StderrBase64 string `json:"stderr_base64,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
	TimedOut     bool   `json:"timed_out"`
	Truncated    bool   `json:"truncated"`
	Error        string `json:"error,omitempty"`
}

func (s *server) handleExec(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodGet, http.MethodPost) {
		return
	}
	req, err := decodeExecRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	cmd, shell, ctx, cancel, err := s.prepareExec(r, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	defer cancel()

	stdout := newLimitedBuffer(s.maxOutput)
	stderr := newLimitedBuffer(s.maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	start := time.Now()
	logOperation(r, "exec", req.Command)
	runErr := cmd.Run()
	duration := time.Since(start)

	resp := execResponse{
		Command:    req.Command,
		Shell:      shell,
		Cwd:        cmd.Dir,
		DurationMS: duration.Milliseconds(),
		TimedOut:   errors.Is(ctx.Err(), context.DeadlineExceeded),
		Truncated:  stdout.Truncated() || stderr.Truncated(),
	}
	resp.ExitCode, resp.Error = exitResult(runErr, resp.TimedOut)
	resp.Stdout, resp.StdoutBase64 = encodeOutput(stdout.Bytes(), req.Base64)
	resp.Stderr, resp.StderrBase64 = encodeOutput(stderr.Bytes(), req.Base64)
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) prepareExec(r *http.Request, req execRequest) (*exec.Cmd, string, context.Context, context.CancelFunc, error) {
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return nil, "", nil, nil, errors.New("command 不能为空")
	}

	timeout := s.defaultTimeout
	if req.Timeout > 0 {
		timeout = time.Duration(req.Timeout) * time.Second
	}
	if timeout > maxExecTimeout {
		timeout = maxExecTimeout
	}

	for _, e := range req.Env {
		if e != "" && !strings.Contains(e, "=") {
			return nil, "", nil, nil, fmt.Errorf("env 项 %q 不是 KEY=VALUE 格式", e)
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	cmd, shell, err := shellCommand(ctx, req.Shell, command)
	if err != nil {
		cancel()
		return nil, "", nil, nil, err
	}

	if req.Cwd != "" {
		dir, err := s.resolvePath(req.Cwd)
		if err != nil {
			cancel()
			return nil, "", nil, nil, err
		}
		info, err := os.Stat(dir)
		if err != nil {
			cancel()
			return nil, "", nil, nil, fmt.Errorf("工作目录不可用: %w", err)
		}
		if !info.IsDir() {
			cancel()
			return nil, "", nil, nil, fmt.Errorf("cwd %q 不是目录", dir)
		}
		cmd.Dir = dir
	} else {
		cmd.Dir = s.workDir
	}

	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), req.Env...)
	}

	configureProcess(cmd)
	// 超时或被客户端取消时终止整个进程树，而不仅是 shell 本身。
	cmd.Cancel = func() error { return terminateTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, shell, ctx, cancel, nil
}

func decodeExecRequest(r *http.Request) (execRequest, error) {
	var req execRequest

	if r.Method == http.MethodGet {
		q := r.URL.Query()
		req.Command = firstNonEmpty(q.Get("cmd"), q.Get("command"))
		req.Shell = q.Get("shell")
		req.Cwd = q.Get("cwd")
		req.Base64 = queryBool(r, "base64", false)
		if v := strings.TrimSpace(q.Get("timeout")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return req, errors.New("timeout 必须是非负整数（秒）")
			}
			req.Timeout = n
		}
		return req, nil
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxExecBody+1))
	if err != nil {
		return req, fmt.Errorf("读取请求体失败: %w", err)
	}
	if int64(len(raw)) > maxExecBody {
		return req, fmt.Errorf("请求体超过 %d 字节", maxExecBody)
	}

	mediaType := ""
	if ct := r.Header.Get("Content-Type"); strings.TrimSpace(ct) != "" {
		if parsed, _, err := mime.ParseMediaType(ct); err == nil {
			mediaType = parsed
		}
	}

	switch mediaType {
	case "application/json", "":
		if len(bytes.TrimSpace(raw)) == 0 {
			return req, errors.New("请求体为空")
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return req, fmt.Errorf("JSON 解析失败: %w", err)
		}
	case "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(raw))
		if err != nil {
			return req, fmt.Errorf("表单解析失败: %w", err)
		}
		req.Command = firstNonEmpty(values.Get("cmd"), values.Get("command"))
		req.Shell = values.Get("shell")
		req.Cwd = values.Get("cwd")
		req.Base64 = parseBool(values.Get("base64"), false)
		if v := strings.TrimSpace(values.Get("timeout")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return req, errors.New("timeout 必须是正整数（秒）")
			}
			req.Timeout = n
		}
	case "text/plain":
		req.Command = string(raw)
	default:
		return req, fmt.Errorf("不支持的 Content-Type %q", mediaType)
	}
	return req, nil
}

func exitResult(err error, timedOut bool) (int, string) {
	if err == nil {
		return 0, ""
	}
	if timedOut {
		return -1, "命令执行超时，已终止进程"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), ""
	}
	return -1, err.Error()
}

// encodeOutput 输出优先返回 UTF-8 文本；非 UTF-8（例如中文 Windows 的 GBK）
// 会额外返回 base64，便于调用方无损还原。
func encodeOutput(raw []byte, forceBase64 bool) (string, string) {
	if len(raw) == 0 {
		return "", ""
	}
	if forceBase64 {
		return "", base64.StdEncoding.EncodeToString(raw)
	}
	if utf8.Valid(raw) {
		return string(raw), ""
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD"), base64.StdEncoding.EncodeToString(raw)
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]byte, b.buf.Len())
	copy(out, b.buf.Bytes())
	return out
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}
