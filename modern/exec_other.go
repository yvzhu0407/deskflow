//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

func runHiddenCmd(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...)
}

func openInSystemBrowser(targetURL string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", targetURL).Start()
	}
	return exec.Command("xdg-open", targetURL).Start()
}

func revealInFileManager(targetPath string, isFile bool) error {
	if runtime.GOOS == "darwin" {
		if isFile {
			return exec.Command("open", "-R", targetPath).Start()
		}
		return exec.Command("open", targetPath).Start()
	}
	return exec.Command("xdg-open", targetPath).Start()
}
