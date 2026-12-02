// Command winremote 提供一个带 HTTP Basic 认证的远程命令执行与文件传输服务。
//
// 默认监听 :8443 并自动生成自签名证书，只提供 HTTPS。
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// version 可通过 -ldflags "-X main.version=..." 覆盖。
var version = "0.5.0"

// maxExecTimeout 限制单条命令能申请的最长超时，避免异常请求长期占用资源。
const maxExecTimeout = 24 * time.Hour

type server struct {
	username       string
	password       string
	workDir        string
	maxUpload      int64
	maxOutput      int
	defaultTimeout time.Duration
	started        time.Time
	hostname       string
}

func main() {
	log.SetFlags(log.Ltime)
	log.SetPrefix("")

	var (
		addr           = flag.String("addr", ":8443", "HTTPS 监听地址，例如 :8443、127.0.0.1:8443")
		flagUser       = flag.String("user", "admin", "HTTP Basic 认证用户名")
		flagPassword   = flag.String("password", "", "HTTP Basic 认证密码；为空时读 WINREMOTE_PASSWORD，仍为空则随机生成 8 位 hex")
		certFile       = flag.String("cert", "", "TLS 证书文件；与 -key 都不提供时自动生成自签名证书")
		keyFile        = flag.String("key", "", "TLS 私钥文件；与 -cert 必须同时提供")
		maxUpload      = flag.Int64("max-upload", 2<<30, "单个上传文件大小上限（字节，0 表示不限制）")
		maxOutput      = flag.Int("max-output", 1<<20, "单次命令 stdout/stderr 各自最多采集的字节数")
		defaultTimeout = flag.Duration("timeout", 60*time.Second, "命令默认超时时间")
		printVersion   = flag.Bool("version", false, "打印版本号后退出")
	)
	flag.Parse()

	if *printVersion {
		fmt.Printf("winremote %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		return
	}

	if *maxUpload < 0 {
		log.Fatal("-max-upload 不能为负数")
	}
	if *maxOutput <= 0 {
		log.Fatal("-max-output 必须大于 0")
	}
	if *defaultTimeout <= 0 {
		log.Fatal("-timeout 必须大于 0")
	}

	workDir, err := os.Getwd()
	if err != nil {
		log.Fatalf("无法获取当前工作目录: %v", err)
	}

	username, password, generated := resolveCredentials(*flagUser, *flagPassword)

	tlsConfig, selfSigned, err := buildTLSConfig(*certFile, *keyFile)
	if err != nil {
		log.Fatalf("准备 TLS 证书失败: %v", err)
	}

	s := &server{
		username:       username,
		password:       password,
		workDir:        workDir,
		maxUpload:      *maxUpload,
		maxOutput:      *maxOutput,
		defaultTimeout: *defaultTimeout,
		started:        time.Now(),
	}
	if hostname, err := os.Hostname(); err == nil {
		s.hostname = hostname
	}

	httpServer := &http.Server{
		Handler:           s.routes(),
		TLSConfig:         tlsConfig,
		ErrorLog:          log.New(tlsErrorFilter{}, "", 0),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("监听 %s 失败: %v", *addr, err)
	}

	listenAddr := ln.Addr().String()
	urls := advertisedURLs(listenAddr)
	base := primaryBase(urls, listenAddr)
	printBanner(listenAddr, urls, base, s, generated, selfSigned)
	fmt.Println("复制给智能体（含凭据，请勿公开分享）：")
	fmt.Println(agentPrompt(base, s, selfSigned))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() { serveErr <- httpServer.ServeTLS(ln, "", "") }()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("服务异常退出: %v", err)
		}
	case <-ctx.Done():
		log.Println("收到退出信号，正在关闭服务…")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("关闭服务时出错: %v", err)
		}
	}
}

// resolveCredentials 决定 Basic 认证的用户名和密码。
// 优先级：命令行显式参数 > 环境变量 > 默认值（admin / 随机 8 位 hex）。
func resolveCredentials(flagUser, flagPassword string) (string, string, bool) {
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	username := strings.TrimSpace(os.Getenv("WINREMOTE_USER"))
	if username == "" {
		username = "admin"
	}
	if explicit["user"] {
		username = strings.TrimSpace(flagUser)
	}
	if err := validateUsername(username); err != nil {
		log.Fatalf("无效的用户名: %v", err)
	}

	password := os.Getenv("WINREMOTE_PASSWORD")
	if explicit["password"] {
		password = flagPassword
	}
	generated := false
	if password == "" {
		var err error
		password, err = randomHex(4)
		if err != nil {
			log.Fatalf("生成随机密码失败: %v", err)
		}
		generated = true
	}
	return username, password, generated
}

func printBanner(listenAddr string, urls []string, base string, s *server, generated, selfSigned bool) {
	fmt.Println()
	fmt.Println("  winremote v" + version)
	if isAllInterfaces(listenAddr) {
		fmt.Println("  监听: " + listenAddr + "   (所有网卡)")
	} else {
		fmt.Println("  监听: " + listenAddr)
	}
	if len(urls) == 0 {
		fmt.Println("  地址: " + base + "   (请替换为服务器实际 IP)")
	} else {
		const maxShown = 4
		for i, u := range urls {
			if i >= maxShown {
				break
			}
			if i == 0 {
				fmt.Println("  地址: " + u + "/")
			} else {
				fmt.Println("        " + u + "/")
			}
		}
		if len(urls) > maxShown {
			fmt.Printf("        ... 共 %d 个网卡地址\n", len(urls))
		}
	}
	fmt.Println("  认证: HTTP Basic")
	fmt.Println("  用户名: " + s.username)
	if generated {
		fmt.Println("  密码: " + s.password + "   (随机生成，仅本次启动有效)")
	} else {
		fmt.Println("  密码: 已通过 -password 或 WINREMOTE_PASSWORD 设置")
	}
	if selfSigned {
		fmt.Println("  证书: 自签名（客户端需加 -k 或信任该证书）")
	} else {
		fmt.Println("  证书: 自定义证书")
	}
	fmt.Println("  文档: " + base + "/   (Markdown，供智能体直接阅读)")
	fmt.Println("  提示: 仅支持 HTTPS")
	fmt.Println()
}

// agentPrompt 返回一句可直接复制给智能体的提示词。
// 包含真实凭据，因此只输出到启动控制台，不放进公开文档页。
func agentPrompt(base string, s *server, selfSigned bool) string {
	insecure := ""
	if selfSigned {
		insecure = "-k "
	}
	return fmt.Sprintf("请通过阅读 curl %s-sS -u \"%s:%s\" %s/ 来操作这台机器", insecure, s.username, s.password, base)
}

// advertisedURLs 返回客户端可以尝试连接的地址。
// 监听具体地址时直接使用该地址；监听 :port / 0.0.0.0 / [::] 时，
// 自动枚举本机非回环网卡地址，避免把“所有网卡”误显示成 127.0.0.1。
func advertisedURLs(listenAddr string) []string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return []string{"https://" + listenAddr}
	}
	if host != "" && host != "0.0.0.0" && host != "::" {
		return []string{"https://" + net.JoinHostPort(host, port)}
	}

	seen := make(map[string]bool)
	var ips []net.IP
	add := func(ip net.IP) {
		if ip == nil || ip.IsLoopback() || !ip.IsGlobalUnicast() {
			return
		}
		key := ip.String()
		if seen[key] {
			return
		}
		seen[key] = true
		ips = append(ips, ip)
	}

	// 优先使用默认路由所在网卡的地址，再补充其他网卡；IPv4 排在 IPv6 前面。
	add(outboundIP())
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.To4() != nil {
				add(ipNet.IP)
			}
		}
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.To4() == nil {
				add(ipNet.IP)
			}
		}
	}

	urls := make([]string, 0, len(ips))
	for _, ip := range ips {
		urls = append(urls, "https://"+net.JoinHostPort(ip.String(), port))
	}
	return urls
}

func outboundIP() net.IP {
	// UDP Dial 不会真正发包，只用于查询默认路由对应的本机地址。
	conn, err := net.DialTimeout("udp", "8.8.8.8:80", 500*time.Millisecond)
	if err != nil {
		return nil
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return addr.IP
	}
	return nil
}

func isAllInterfaces(listenAddr string) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	return err == nil && (host == "" || host == "0.0.0.0" || host == "::")
}

func primaryBase(urls []string, listenAddr string) string {
	if len(urls) > 0 {
		return urls[0]
	}
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "https://<服务器IP>"
	}
	return "https://<服务器IP>:" + port
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleDocs)
	mux.Handle("/api/health", s.auth(s.handleHealth))
	mux.Handle("/api/exec", s.auth(s.handleExec))
	mux.Handle("/api/upload", s.auth(s.handleUpload))
	mux.Handle("/api/download", s.auth(s.handleDownload))
	mux.Handle("/api/ls", s.auth(s.handleLS))
	return mux
}

// handleDocs 返回面向智能体的 Markdown 文档；/、/index.md、/README.md 等价。
func (s *server) handleDocs(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/", "/index.md", "/README.md":
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	if !methodAllowed(w, r, http.MethodGet, http.MethodHead) {
		return
	}

	host := r.Host
	if host == "" {
		host = "127.0.0.1:8443"
	}
	base := "https://" + host
	body := strings.ReplaceAll(indexMarkdown, "{{base}}", base)
	body = strings.ReplaceAll(body, "{{user}}", s.username)

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        version,
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"hostname":       s.hostname,
		"time":           time.Now().UTC().Format(time.RFC3339),
		"uptime_seconds": int64(time.Since(s.started).Seconds()),
	})
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// logOperation 只记录关键操作，格式：15:22:55 IP 动作 详情。
func logOperation(r *http.Request, action, detail string) {
	log.Printf("%s %s %s", clientIP(r), action, truncateLog(detail, 300))
}

// truncateLog 把多行内容压成一行并限制长度，避免污染日志或打印过长命令。
func truncateLog(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

// tlsErrorFilter 丢弃端口扫描/客户端拒绝证书产生的 TLS 握手噪音，
// 其余底层 HTTP 错误仍写入日志。
type tlsErrorFilter struct{}

func (tlsErrorFilter) Write(p []byte) (int, error) {
	message := strings.TrimSpace(string(p))
	if !strings.Contains(message, "TLS handshake error") {
		log.Print(message)
	}
	return len(p), nil
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
