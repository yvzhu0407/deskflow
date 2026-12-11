package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

//go:embed static
var embeddedStatic embed.FS

type FullUIState struct {
	Core   CoreStatus     `json:"core"`
	Bridge BridgeSnapshot `json:"bridge"`
}

type AppServer struct {
	core       *CoreManager
	bridge     *BridgeService
	uiPort     int
	sseMu      sync.Mutex
	uiWatchers map[chan []byte]struct{}
}

func NewAppServer() *AppServer {
	app := &AppServer{
		uiWatchers: make(map[chan []byte]struct{}),
	}
	app.core = NewCoreManager(func() {
		app.pushUIState()
	})
	app.bridge = NewBridgeService(app.core.DownloadsDir(), func() {
		app.pushUIState()
	})
	return app
}

func (a *AppServer) buildFullState() FullUIState {
	return FullUIState{
		Core:   a.core.Status(),
		Bridge: a.bridge.Snapshot(),
	}
}

func (a *AppServer) pushUIState() {
	raw, err := json.Marshal(a.buildFullState())
	if err != nil {
		return
	}
	a.sseMu.Lock()
	watchers := make([]chan []byte, 0, len(a.uiWatchers))
	for ch := range a.uiWatchers {
		watchers = append(watchers, ch)
	}
	a.sseMu.Unlock()

	for _, ch := range watchers {
		select {
		case ch <- raw:
		default:
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
}

func (a *AppServer) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		ch := make(chan []byte, 8)
		a.sseMu.Lock()
		a.uiWatchers[ch] = struct{}{}
		a.sseMu.Unlock()

		defer func() {
			a.sseMu.Lock()
			if _, ok := a.uiWatchers[ch]; ok {
				delete(a.uiWatchers, ch)
				close(ch)
			}
			a.sseMu.Unlock()
		}()

		initBytes, _ := json.Marshal(a.buildFullState())
		_, _ = fmt.Fprintf(w, "data: %s\n\n", initBytes)
		flusher.Flush()

		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg, open := <-ch:
				if !open {
					return
				}
				_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
				flusher.Flush()
			case <-ticker.C:
				_, _ = fmt.Fprint(w, ": ping\n\n")
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("/api/core/save", func(w http.ResponseWriter, r *http.Request) {
		var cfg CoreConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if err := a.core.SaveConfig(cfg); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		saved := a.core.ReadConfig()
		a.bridge.ApplyConfig(saved, a.uiPort)
		if a.core.Status().Running {
			_ = a.core.StartCore()
		}
		a.pushUIState()
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/core/start", func(w http.ResponseWriter, _ *http.Request) {
		if err := a.core.StartCore(); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		a.bridge.ApplyConfig(a.core.ReadConfig(), a.uiPort)
		a.pushUIState()
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/core/stop", func(w http.ResponseWriter, _ *http.Request) {
		a.core.StopCore()
		a.pushUIState()
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/ports/share", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Port   int    `json:"port"`
			Shared bool   `json:"shared"`
			Label  string `json:"label"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		a.bridge.SetPortShared(req.Port, req.Shared, req.Label)
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/ports/refresh", func(w http.ResponseWriter, _ *http.Request) {
		a.bridge.RefreshLocalPorts(a.uiPort)
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/client/disconnect", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Port         int  `json:"port"`
			Disconnected bool `json:"disconnected"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		a.bridge.SetClientPortDisconnected(req.Port, req.Disconnected)
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/downloads/toggle", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Shared bool `json:"shared"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		a.bridge.SetDownloadsShared(req.Shared)
		writeJSON(w, http.StatusOK, a.buildFullState())
	})

	mux.HandleFunc("/api/downloads/list", func(w http.ResponseWriter, _ *http.Request) {
		snap := a.bridge.Snapshot()
		if snap.Role == "server" {
			items, err := a.bridge.ListLocalDownloads()
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"source": "local", "files": items})
			return
		}
		if !snap.RemoteDownloadsOn {
			writeJSON(w, http.StatusOK, map[string]any{"source": "remote", "files": []SharedFileItem{}, "disabled": true})
			return
		}
		items, err := a.bridge.FetchRemoteDownloadsList()
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"source": "remote", "files": items})
	})

	mux.HandleFunc("/api/downloads/pull", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name   string `json:"name"`
			Reveal bool   `json:"reveal"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		savedPath, err := a.bridge.PullRemoteFileToLocalDownloads(req.Name)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		if req.Reveal {
			_ = revealInFileManager(savedPath, true)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"savedPath": savedPath,
			"fileName":  filepath.Base(savedPath),
		})
	})

	mux.HandleFunc("/api/downloads/upload", func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Query().Get("name"))
		if name == "" || name == "." || name == ".." {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("文件名无效"))
			return
		}
		snap := a.bridge.Snapshot()
		if snap.Role == "client" {
			savedAs, err := a.bridge.PushStreamToRemoteDownloads(name, r.Body)
			if err != nil {
				writeErr(w, http.StatusBadGateway, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "savedAs": savedAs})
			return
		}
		// Server side: save directly into local Downloads so peer immediately sees it
		dest := uniqueDownloadDestination(a.core.DownloadsDir(), name)
		fp, err := os.Create(dest)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		_, copyErr := r.Body.Read(nil)
		if _, err := fp.ReadFrom(r.Body); err != nil {
			copyErr = err
		}
		_ = fp.Close()
		if copyErr != nil {
			_ = os.Remove(dest)
			writeErr(w, http.StatusInternalServerError, copyErr)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "savedAs": filepath.Base(dest)})
	})

	mux.HandleFunc("/api/open-url", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if err := openInSystemBrowser(req.URL); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/reveal-downloads", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if name != "" {
			full := filepath.Join(a.core.DownloadsDir(), filepath.Base(name))
			if _, err := os.Stat(full); err == nil {
				_ = revealInFileManager(full, true)
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
		}
		_ = revealInFileManager(a.core.DownloadsDir(), false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		go func() {
			time.Sleep(120 * time.Millisecond)
			if requestAppTerminate != nil {
				requestAppTerminate()
			} else {
				a.bridge.Stop()
				os.Exit(0)
			}
		}()
	})

	subFS, err := fs.Sub(embeddedStatic, "static")
	if err == nil {
		mux.Handle("/", http.FileServer(http.FS(subFS)))
	}
}

func main() {
	headless := flag.Bool("headless", false, "run bridge & UI server without opening native WebView window")
	listenPort := flag.Int("ui-port", 0, "local HTTP port for UI (0 = auto)")
	flag.Parse()

	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*listenPort))
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to listen local UI port: %v\n", err)
		os.Exit(1)
	}

	app := NewAppServer()
	app.uiPort = ln.Addr().(*net.TCPAddr).Port

	mux := http.NewServeMux()
	app.registerRoutes(mux)

	srv := &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(ln)
	}()

	cfg := app.core.ReadConfig()
	app.bridge.ApplyConfig(cfg, app.uiPort)

	// If deskflow-core is not yet running, auto-start it according to existing config
	if !app.core.Status().Running {
		if cfg.Mode == "server" || (cfg.Mode == "client" && cfg.RemoteHost != "") {
			_ = app.core.StartCore()
		}
	}

	uiURL := fmt.Sprintf("http://127.0.0.1:%d", app.uiPort)
	if *headless {
		fmt.Printf("Deskflow Studio headless UI running at %s\n", uiURL)
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		app.bridge.Stop()
		return
	}

	_ = runNativeWindow(uiURL, func() {
		app.bridge.Stop()
	})
}
