//go:build windows

package main

import (
	"os/exec"
	"strconv"
	"syscall"
)

// CREATE_NO_WINDOW：即使用户从控制台启动服务，也不要为子进程弹出窗口。
const createNoWindow = 0x08000000

func configureProcess(cmd *exec.Cmd) {
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.HideWindow = true
	attr.CreationFlags |= createNoWindow
	cmd.SysProcAttr = attr
}

// terminateTree 用 taskkill /T 结束整个进程树（例如 cmd 启动的 ping）。
func terminateTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	kill := exec.Command("taskkill.exe", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := kill.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
