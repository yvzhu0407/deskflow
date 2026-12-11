//go:build windows

package main

import (
	"fmt"

	"github.com/jchv/go-webview2"
)

var requestAppTerminate func()

func runNativeWindow(url string, onBeforeQuit func()) error {
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  "Deskflow Studio",
			Width:  960,
			Height: 680,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("failed to initialize Windows WebView2")
	}
	defer func() {
		if onBeforeQuit != nil {
			onBeforeQuit()
		}
		w.Destroy()
	}()

	w.SetSize(960, 680, webview2.HintNone)
	w.Navigate(url)

	requestAppTerminate = func() {
		w.Dispatch(func() {
			w.Terminate()
		})
	}

	w.Run()
	return nil
}
