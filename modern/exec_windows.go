//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

func runHiddenCmd(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
	return cmd
}

func openInSystemBrowser(targetURL string) error {
	return runHiddenCmd("rundll32", "url.dll,FileProtocolHandler", targetURL).Start()
}

func revealInFileManager(targetPath string, isFile bool) error {
	if isFile {
		return exec.Command("explorer.exe", "/select,", targetPath).Start()
	}
	return exec.Command("explorer.exe", targetPath).Start()
}
