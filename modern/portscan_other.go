//go:build !darwin && !windows

package main

func scanSystemListeningPorts(_ map[int]bool) []ScannedPort {
	return nil
}

func runNativeWindow(_ string, _ func()) error {
	select {}
}
