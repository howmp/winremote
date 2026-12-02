# winremote

[![build](https://github.com/howmp/winremote/actions/workflows/build.yml/badge.svg)](https://github.com/howmp/winremote/actions/workflows/build.yml)

用 **Go 1.20** 实现的单文件远程运维服务：远程执行命令、上传/下载文件。

- **HTTP Basic 认证**：默认用户名 `admin`；未指定密码时随机生成 8 位 hex 并打印在启动日志
- **面向智能体的文档**：主页直接返回 Markdown，包含全部 `curl` 示例
- 命令执行：`cmd` / `powershell` / `pwsh`（Windows），`sh` / `bash` / `zsh`（Unix）
- 支持超时、结束整个进程树
- 上传支持 multipart 与原始请求体；下载支持 Range 断点续传
- 文件接口不限制目录，以服务进程权限访问任意路径；建议用低权限账户运行
- **默认 HTTPS**：监听 `:8443`，未提供证书时自动生成自签名证书；也可用 `-cert`/`-key` 指定证书

## 下载

最新二进制见 [Releases](https://github.com/howmp/winremote/releases)，包含 Windows 386/amd64、Linux amd64/arm64、macOS arm64。

## 构建

项目使用 `g` 管理 Go 版本，先切到 1.20：

```bash
g use 1.20
go version          # go version go1.20 windows/amd64

# Windows 32 位，更通用；64 位 Windows 也能直接运行
GOOS=windows GOARCH=386 go build -trimpath -ldflags "-s -w" -o bin/winremote.exe .
```

也可以直接：

```bash
make build          # 当前平台；Windows 下默认编译 32 位
make windows        # Windows 386，更通用
make windows-amd64  # Windows amd64
make linux          # Linux amd64
make linux-arm64    # Linux arm64
make darwin         # macOS arm64
```

## 运行

```bash
# 默认监听 :8443（所有网卡），HTTPS 自签名证书，用户名 admin，随机密码打印在日志里
./bin/winremote.exe

# 指定密码
./bin/winremote.exe -addr :8443 -user admin -password "your-strong-password"
```

启动示例：

```
  winremote v0.5.0
  监听: [::]:8443   (所有网卡)
  地址: https://192.168.1.23:8443/
  认证: HTTP Basic
  用户名: admin
  密码: 9f3c1a7e   (随机生成，仅本次启动有效)
  证书: 自签名（客户端需加 -k 或信任该证书）
  文档: https://192.168.1.23:8443/   (Markdown，供智能体直接阅读)
```

监听 `:8443` 时，`地址` 会自动列出本机非回环网卡 IP（默认路由所在网卡优先），不再显示 `127.0.0.1`。

启动后还会打印一句带凭据的“复制给智能体”提示词，直接复制给智能体即可，例如：

```
复制给智能体（含凭据，请勿公开分享）：
请通过阅读 curl -k -sS -u "admin:9f3c1a7e" https://192.168.1.23:8443/ 来操作这台机器
```

打开启动日志中显示的地址（例如 <https://192.168.1.23:8443/>）即可看到 Markdown 接口文档；`/index.md` 返回同一份内容。

### 参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-addr` | `:8443` | HTTPS 监听地址；`:8443`、`127.0.0.1:8443` 等 |
| `-user` | `admin` | Basic 认证用户名（字母、数字和 `.` `_` `-` `@`） |
| `-password` | 空 | Basic 认证密码；为空时读 `WINREMOTE_PASSWORD`，仍为空则随机生成 8 位 hex |
| `-cert` | 空 | TLS 证书文件；与 `-key` 都不提供时自动生成自签名证书 |
| `-key` | 空 | TLS 私钥文件；与 `-cert` 必须同时提供 |
| `-max-upload` | `2147483648` | 单文件上传上限（字节），`0` 表示不限制 |
| `-max-output` | `1048576` | 单次命令 stdout/stderr 各自最大采集字节数 |
| `-timeout` | `60s` | 命令默认超时时间 |
| `-version` | | 打印版本后退出 |

凭据优先级：命令行显式参数 > 环境变量 > 默认值。环境变量为 `WINREMOTE_USER`、`WINREMOTE_PASSWORD`。

> 默认监听 `:8443` 意味着所有网卡可访问，且默认使用自签名证书。客户端需加 `-k`，生产环境建议用 `-cert`/`-key` 换成受信任证书。

## 认证

所有 `/api/*` 接口都需要 HTTP Basic 认证：

```bash
curl -k -u admin:9f3c1a7e https://192.168.1.23:8443/api/health
```

认证失败返回 `401`，响应头包含：

```http
WWW-Authenticate: Basic realm="winremote", charset="UTF-8"
```

响应体：

```json
{"error":"unauthorized","message":"需要 HTTP Basic 认证，请使用 curl -u <用户名>:<密码>（自签名证书需加 -k）"}
```

## 接口

| 方法 | 路径 | 认证 | 说明 |
| --- | --- | --- | --- |
| GET | `/` | 否 | Markdown 文档 |
| GET | `/index.md` | 否 | 同文档 |
| GET | `/api/health` | 是 | 健康检查 |
| POST | `/api/exec` | 是 | 执行命令 |
| POST | `/api/upload` | 是 | 上传文件 |
| GET | `/api/download` | 是 | 下载文件 |
| GET | `/api/ls` | 是 | 浏览目录 |

完整字段表、响应示例和错误码见主页 Markdown（`web/index.md`）。

### 执行命令

```bash
AUTH="admin:9f3c1a7e"
BASE="https://192.168.1.23:8443"

curl -k -sS -u "$AUTH" \
  -H "Content-Type: application/json" \
  -d '{"command":"whoami && ipconfig","shell":"cmd","timeout":30}' \
  "$BASE/api/exec"
```

```json
{
  "command": "whoami",
  "shell": "cmd",
  "cwd": "C:\\work",
  "exit_code": 0,
  "stdout": "desktop-01\\admin\r\n",
  "stderr": "",
  "duration_ms": 18,
  "timed_out": false,
  "truncated": false
}
```

- HTTP 200 表示命令已执行；命令失败时仍返回 200，需要读取 `exit_code`
- 超时返回 `exit_code: -1`、`timed_out: true`，并结束整个进程树
- 也支持表单（`command`/`shell`/`cwd`/`timeout`）和 `text/plain` 请求体
- GET 方式：`/api/exec?cmd=whoami&shell=cmd&timeout=30`（命令会进入 URL）
- 输出非 UTF-8 时附带 `stdout_base64` / `stderr_base64`

### 上传

```bash
# multipart，可多个文件
curl -k -sS -u "$AUTH" \
  -F "file=@./a.txt" -F "file=@./b.bin" \
  "$BASE/api/upload?dir=./inbox"

# 原始请求体
curl -k -sS -u "$AUTH" \
  --data-binary @./data.bin \
  "$BASE/api/upload?dir=./inbox&name=data.bin"
```

`dir` 默认 `.`，不存在时自动创建；`overwrite=0` 时目标已存在返回 `409`。响应包含每个文件的路径、大小和 `sha256`。

### 下载

```bash
curl -k -sS -u "$AUTH" -OJ "$BASE/api/download?path=./inbox/a.txt"
```

支持 `Range`、`HEAD`、`If-Modified-Since`。

### 列目录

```bash
curl -k -sS -u "$AUTH" "$BASE/api/ls?path=.&limit=200"
```

返回 `path`、`parent`、`count`、`truncated`、`entries`。

## 日志

只记录关键操作，不记录健康检查、文档浏览和其他普通请求。格式：

```
15:22:55 192.168.1.23 exec whoami
15:22:58 192.168.1.23 upload D:\share\inbox\a.txt
15:23:01 192.168.1.23 download D:\share\inbox\a.txt
15:23:03 192.168.1.23 ls D:\share\inbox
```

命令内容会以明文写入日志，长内容会截断到 300 字符。

## 安全说明

- 默认使用自签名证书，每次启动都会重新生成；客户端可用 `-k` 跳过校验，或改用 `-cert`/`-key` 指定受信任证书
- TLS 保护传输中的 Basic 凭据，但客户端仍应避免在不可信网络使用 `-k`
- 默认监听 `:8443` 所有网卡；不需要远程访问时请改为 `127.0.0.1:8443`
- 对外暴露时至少使用强密码和受信任证书
- 文件接口不限制目录，可访问服务进程权限内的任意路径；请用低权限账户运行
- 只记录 exec、upload、download、ls 关键操作，不记录普通请求、查询参数和认证头

## 测试

```bash
go test ./...
go vet ./...
```

覆盖 Basic 认证、默认凭据、TLS 自签名证书、Markdown 文档、命令执行/超时、上传下载、关键操作日志、PowerShell 退出码等。Windows 上会额外测试 `powershell.exe`；其他平台自动跳过。

## 项目结构

```
main.go          启动、路由、日志、健康检查、Markdown 文档服务
auth.go          HTTP Basic 认证与用户名校验
tls.go           自签名证书生成与 TLS 配置
exec.go          命令执行、超时
file.go          上传、下载、目录浏览
shell_windows.go Windows shell 构造（cmd / PowerShell）
shell_unix.go    Unix shell 构造
proc_windows.go  进程树结束
proc_unix.go     进程组结束
ui.go            内嵌 Markdown 文档
web/index.md     面向智能体的接口文档
main_test.go     测试
```
