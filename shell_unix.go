//go:build !windows

package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

func defaultShell() string { return "sh" }

func shellCommand(ctx context.Context, shell, command string) (*exec.Cmd, string, error) {
	sh := strings.ToLower(strings.TrimSpace(shell))
	if sh == "" {
		sh = defaultShell()
	}
	switch sh {
	case "sh", "/bin/sh", "dash":
		return exec.CommandContext(ctx, "sh", "-c", command), "sh", nil
	case "bash", "/bin/bash":
		return exec.CommandContext(ctx, "bash", "-c", command), "bash", nil
	case "zsh", "/bin/zsh":
		return exec.CommandContext(ctx, "zsh", "-c", command), "zsh", nil
	default:
		return nil, "", fmt.Errorf("不支持的 shell %q；Unix 可用：sh、bash、zsh", shell)
	}
}
