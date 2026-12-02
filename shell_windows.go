//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unicode/utf16"
)

func defaultShell() string { return "cmd" }

// shellCommand 在 Windows 上使用原生命令行，避免 Go 默认的 argv 转义规则
// 破坏 cmd.exe / PowerShell 自身的引号语义。
func shellCommand(ctx context.Context, shell, command string) (*exec.Cmd, string, error) {
	sh := strings.ToLower(strings.TrimSpace(shell))
	if sh == "" {
		sh = defaultShell()
	}
	switch sh {
	case "cmd", "cmd.exe":
		cmd := exec.CommandContext(ctx, "cmd.exe")
		// /s 让 cmd 去掉最外层引号，从而保留命令内部的引号。
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CmdLine: `cmd.exe /d /s /c "` + command + `"`,
		}
		return cmd, "cmd", nil
	case "powershell", "powershell.exe", "ps":
		return powershellCommand(ctx, "powershell.exe", command), "powershell", nil
	case "pwsh", "pwsh.exe":
		return powershellCommand(ctx, "pwsh.exe", command), "pwsh", nil
	default:
		return nil, "", fmt.Errorf("不支持的 shell %q；Windows 可用：cmd、powershell、pwsh", shell)
	}
}

// powershellCommand 使用 -EncodedCommand（UTF-16LE + base64）传递脚本，
// 彻底避开多层引号转义问题。
func powershellCommand(ctx context.Context, exe, command string) *exec.Cmd {
	// PowerShell -Command 会把外部命令的非零退出码统一折叠为 1。
	// 在脚本末尾捕获 $? / $LASTEXITCODE，尽量还原真实退出码。
	wrapped := command + `
$__winremote_ok = $?
$__winremote_code = $LASTEXITCODE
if ($null -ne $__winremote_code) { exit $__winremote_code }
if (-not $__winremote_ok) { exit 1 }
`

	units := utf16.Encode([]rune(wrapped))
	buf := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(buf[i*2:], unit)
	}
	encoded := base64.StdEncoding.EncodeToString(buf)
	return exec.CommandContext(ctx, exe,
		"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", encoded,
	)
}
