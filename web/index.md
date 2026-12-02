# winremote

远程命令执行与文件传输服务。所有 `/api/*` 使用 HTTP Basic 认证，只支持 HTTPS；默认使用启动时生成的自签名证书。

## 快速开始

```bash
BASE="{{base}}"
AUTH="{{user}}:<密码>"    # 密码见启动日志

curl -k -sS -u "$AUTH" "$BASE/api/health"
curl -k -sS -u "$AUTH" -H "Content-Type: application/json" \
  -d '{"command":"whoami","shell":"cmd"}' "$BASE/api/exec"
```

Windows 用 `curl.exe`。自签名证书需要 `-k`；换成受信任证书后可去掉。认证失败返回 `401` 和 `WWW-Authenticate: Basic`。

## 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/health` | 健康检查 |
| POST | `/api/exec` | 执行命令 |
| POST | `/api/upload` | 上传文件 |
| GET | `/api/download` | 下载文件 |
| GET | `/api/ls` | 列目录 |
| GET | `/`, `/index.md` | 本文档，无需认证 |

错误统一为 `{"error":"...","message":"..."}`。状态码：400 参数/路径，401 认证，404 不存在，409 冲突，413 文件过大。

## 执行命令

`POST /api/exec`，JSON 字段：

| 字段 | 说明 |
| --- | --- |
| `command` | 必填 |
| `shell` | `cmd`（Windows 默认）、`powershell`、`pwsh`、`sh`（Unix 默认）、`bash`、`zsh` |
| `cwd` | 工作目录 |
| `timeout` | 超时秒数，默认 60，最大 86400 |
| `env` | 追加环境变量，如 `["K=V"]` |
| `base64` | 为 true 时只返回 base64 输出 |

```bash
curl -k -sS -u "$AUTH" -H "Content-Type: application/json" \
  -d '{"command":"whoami && ipconfig","shell":"cmd"}' \
  "$BASE/api/exec"
```

```json
{"command":"whoami","shell":"cmd","cwd":"C:\\work","exit_code":0,"stdout":"...","stderr":"","duration_ms":18,"timed_out":false,"truncated":false}
```

- HTTP 200 表示命令已执行，命令失败仍返回 200，看 `exit_code`
- 超时返回 `exit_code=-1`、`timed_out=true`，并结束整个进程树
- 非 UTF-8 输出附带 `stdout_base64` / `stderr_base64`
- 也支持 `GET /api/exec?cmd=...&shell=...`，但命令会进入 URL

## 文件

```bash
# 上传，multipart 可多文件；dir 默认 .，overwrite=0 时冲突返回 409
curl -k -sS -u "$AUTH" -F "file=@a.txt" "$BASE/api/upload?dir=./inbox"

# 下载，支持 Range
curl -k -sS -u "$AUTH" -OJ "$BASE/api/download?path=./inbox/a.txt"

# 列目录
curl -k -sS -u "$AUTH" "$BASE/api/ls?path=.&limit=200"
```

上传响应包含 `path`、`size`、`sha256`；原始请求体上传需加 `?name=文件名`。列目录响应包含 `path`、`parent`、`count`、`truncated`、`entries[]`（`name`、`path`、`is_dir`、`size`、`mode`、`mod_time`）。

## 注意

- 相对路径基于服务进程工作目录；文件接口不限制目录，可访问服务进程权限内的任意路径
- 只支持 HTTPS；默认自签名证书每次启动都会重新生成，`-k` 会跳过证书校验
