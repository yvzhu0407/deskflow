package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ScannedPort struct {
	Port        int    `json:"port"`
	PID         int    `json:"pid"`
	ProcessName string `json:"processName"`
}

type ServerPortItem struct {
	Port          int    `json:"port"`
	PID           int    `json:"pid"`
	ProcessName   string `json:"processName"`
	Shared        bool   `json:"shared"`
	Manual        bool   `json:"manual"`
	ActiveTunnels int64  `json:"activeTunnels"`
}

type ClientPortItem struct {
	Port               int    `json:"port"`
	ProcessName        string `json:"processName"`
	Listening          bool   `json:"listening"`
	DisconnectedByUser bool   `json:"disconnectedByUser"`
	ErrorText          string `json:"errorText"`
	ActiveTunnels      int64  `json:"activeTunnels"`
}

type SharedFileItem struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
}

type BridgeWireState struct {
	ServerName      string           `json:"serverName"`
	DownloadsShared bool             `json:"downloadsShared"`
	SharedPorts     []ScannedPort    `json:"sharedPorts"`
	Timestamp       int64            `json:"timestamp"`
}

type BridgeSnapshot struct {
	Role               string           `json:"role"` // "server" | "client"
	BridgePort         int              `json:"bridgePort"`
	ConnectedClients   int              `json:"connectedClients"`
	ControlConnected   bool             `json:"controlConnected"`
	RemoteServerName   string           `json:"remoteServerName"`
	RemoteHost         string           `json:"remoteHost"`
	DownloadsShared    bool             `json:"downloadsShared"`
	RemoteDownloadsOn  bool             `json:"remoteDownloadsOn"`
	SyncedFilesCount   int              `json:"syncedFilesCount"`
	LastSyncedFile     string           `json:"lastSyncedFile"`
	SharedPorts        []ServerPortItem `json:"sharedPorts"`
	DetectedPorts      []ServerPortItem `json:"detectedPorts"`
	ClientPorts        []ClientPortItem `json:"clientPorts"`
}

type clientLocalListener struct {
	port        int
	procName    string
	ln          net.Listener
	errText     string
	activeCount atomic.Int64
	connsMu     sync.Mutex
	conns       map[net.Conn]struct{}
}

type BridgeService struct {
	mu sync.Mutex

	role            string // "server" | "client"
	corePort        int
	bridgePort      int
	serverName      string
	remoteHost      string
	downloadsDir    string
	dlSync          *DownloadsAutoSync
	onStateChange   func()

	// Server state
	httpSrv         *http.Server
	bridgeLn        net.Listener
	scanned         map[int]ScannedPort
	manualPorts     map[int]string
	sharedSet       map[int]bool
	downloadsShared bool
	srvTunnels      map[int]*atomic.Int64
	srvConns        map[int]map[net.Conn]struct{}
	sseClients      map[chan []byte]struct{}

	// Client state
	clientCancel         context.CancelFunc
	dlSyncCancel         context.CancelFunc
	controlConnected     bool
	remoteServerName     string
	remoteDownloadsOn    bool
	remoteShared         map[int]ScannedPort
	userDisconnected     map[int]bool
	clientListeners      map[int]*clientLocalListener
}

func NewBridgeService(downloadsDir string, onStateChange func()) *BridgeService {
	b := &BridgeService{
		downloadsDir:     downloadsDir,
		onStateChange:    onStateChange,
		scanned:          make(map[int]ScannedPort),
		manualPorts:      make(map[int]string),
		sharedSet:        make(map[int]bool),
		srvTunnels:       make(map[int]*atomic.Int64),
		srvConns:         make(map[int]map[net.Conn]struct{}),
		sseClients:       make(map[chan []byte]struct{}),
		remoteShared:     make(map[int]ScannedPort),
		userDisconnected: make(map[int]bool),
		clientListeners:  make(map[int]*clientLocalListener),
	}
	b.dlSync = NewDownloadsAutoSync(downloadsDir, func() {
		b.notifyUI()
	})
	return b
}

func isIgnoredProcessName(name string) bool {
	lower := strings.ToLower(strings.TrimSuffix(name, ".exe"))
	switch lower {
	case "controlcenter", "controlce", "rapportd", "mdnsresponder", "systemuiserver",
		"windowserver", "sharingd", "airplayxpchelper", "deskflow", "deskflow-core",
		"deskflow-daemon", "deskflow-studio", "svchost", "system", "lsass", "wininit",
		"services", "spoolsv", "antigravity", "language_server_macos_arm",
		"qq", "qqexdoc", "wechat", "wechatappex", "wpscloudsvr", "wpsoffice",
		"lark", "larkhelper", "feishu", "orca", "clash-verge", "verge-mihomo",
		"uubooster", "atrust", "accessclient", "agy":
		return true
	}
	return false
}

func (b *BridgeService) notifyUI() {
	if b.onStateChange != nil {
		b.onStateChange()
	}
}

func extractPrimaryHost(raw string) string {
	parts := strings.Split(raw, ",")
	if len(parts) == 0 {
		return ""
	}
	h := strings.TrimSpace(parts[0])
	if strings.HasPrefix(h, "http://") || strings.HasPrefix(h, "https://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if host, _, err := net.SplitHostPort(h); err == nil && host != "" {
		return host
	}
	return h
}

func (b *BridgeService) ApplyConfig(cfg CoreConfig, uiListenPort int) {
	bridgePort := cfg.CorePort + 1
	primaryHost := extractPrimaryHost(cfg.RemoteHost)

	b.mu.Lock()
	sameMode := b.role == cfg.Mode && b.bridgePort == bridgePort
	if cfg.Mode == "server" && sameMode && b.bridgeLn != nil {
		b.serverName = cfg.ComputerName
		b.mu.Unlock()
		b.RefreshLocalPorts(uiListenPort)
		return
	}
	if cfg.Mode == "client" && sameMode && b.remoteHost == primaryHost && b.clientCancel != nil {
		b.serverName = cfg.ComputerName
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	b.Stop()

	b.mu.Lock()
	b.role = cfg.Mode
	b.corePort = cfg.CorePort
	b.bridgePort = bridgePort
	b.serverName = cfg.ComputerName
	b.remoteHost = primaryHost
	b.mu.Unlock()

	if cfg.Mode == "server" {
		b.startServer(bridgePort, uiListenPort)
	} else if cfg.Mode == "client" && primaryHost != "" {
		b.startClientLoop(primaryHost, bridgePort)
	}
	b.notifyUI()
}

func (b *BridgeService) Stop() {
	b.mu.Lock()
	if b.dlSyncCancel != nil {
		b.dlSyncCancel()
		b.dlSyncCancel = nil
	}
	if b.clientCancel != nil {
		b.clientCancel()
		b.clientCancel = nil
	}
	b.controlConnected = false
	b.remoteDownloadsOn = false
	b.remoteServerName = ""
	b.remoteShared = make(map[int]ScannedPort)

	for port, cl := range b.clientListeners {
		b.closeClientListenerLocked(port, cl)
	}
	b.clientListeners = make(map[int]*clientLocalListener)

	for ch := range b.sseClients {
		close(ch)
		delete(b.sseClients, ch)
	}
	for port := range b.srvConns {
		b.closeServerPortConnsLocked(port)
	}

	ln := b.bridgeLn
	srv := b.httpSrv
	b.bridgeLn = nil
	b.httpSrv = nil
	b.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = srv.Shutdown(ctx)
		cancel()
	}
}

// ==================== SERVER MODE ====================

func (b *BridgeService) startServer(bridgePort int, uiListenPort int) {
	mux := http.NewServeMux()
	mux.HandleFunc("/bridge/state", b.handleBridgeState)
	mux.HandleFunc("/bridge/events", b.handleBridgeSSE)
	mux.HandleFunc("/bridge/tunnel", b.handleBridgeTunnel)
	mux.HandleFunc("/bridge/downloads/list", b.handlePeerDownloadsList)
	mux.HandleFunc("/bridge/downloads/file", b.handlePeerDownloadsFile)
	mux.HandleFunc("/bridge/downloads/upload", b.handlePeerDownloadsUpload)

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", bridgePort))
	if err != nil {
		return
	}
	srv := &http.Server{Handler: mux}

	ctx, cancel := context.WithCancel(context.Background())
	b.mu.Lock()
	b.bridgeLn = ln
	b.httpSrv = srv
	b.clientCancel = cancel
	b.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	b.RefreshLocalPorts(uiListenPort)

	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				b.RefreshLocalPorts(uiListenPort)
			}
		}
	}()
}

func (b *BridgeService) RefreshLocalPorts(uiListenPort int) {
	b.mu.Lock()
	if b.role != "server" {
		b.mu.Unlock()
		return
	}
	exclude := map[int]bool{
		b.corePort:   true,
		b.bridgePort: true,
		uiListenPort: true,
		22:           true,
		5000:         true,
		7000:         true,
		33331:        true,
	}
	b.mu.Unlock()

	list := scanSystemListeningPorts(exclude)
	latest := make(map[int]ScannedPort, len(list))
	for _, item := range list {
		latest[item.Port] = item
	}

	b.mu.Lock()
	changed := len(latest) != len(b.scanned)
	if !changed {
		for k, v := range latest {
			if old, ok := b.scanned[k]; !ok || old.ProcessName != v.ProcessName {
				changed = true
				break
			}
		}
	}
	b.scanned = latest

	sharedModified := false
	for port := range b.sharedSet {
		_, inScanned := b.scanned[port]
		_, inManual := b.manualPorts[port]
		if !inScanned && !inManual {
			delete(b.sharedSet, port)
			b.closeServerPortConnsLocked(port)
			sharedModified = true
			changed = true
		}
	}

	var wirePayload []byte
	if sharedModified {
		wirePayload = b.encodeWireStateLocked()
	}
	b.mu.Unlock()

	if sharedModified {
		b.broadcastSSE(wirePayload)
	}
	if changed {
		b.notifyUI()
	}
}

func (b *BridgeService) SetPortShared(port int, shared bool, manualLabel string) {
	if port <= 0 || port > 65535 {
		return
	}
	b.mu.Lock()
	if port == b.corePort || port == b.bridgePort {
		b.mu.Unlock()
		return
	}
	if shared {
		if _, ok := b.scanned[port]; !ok {
			if _, okM := b.manualPorts[port]; !okM {
				lbl := strings.TrimSpace(manualLabel)
				if lbl == "" {
					lbl = "custom"
				}
				b.manualPorts[port] = lbl
			}
		}
		b.sharedSet[port] = true
		// Sharing automatically activates the Downloads folder share as well
		wasDlShared := b.downloadsShared
		b.downloadsShared = true
		if !wasDlShared {
			go b.dlSync.CaptureBaseline()
		}
	} else {
		delete(b.sharedSet, port)
		if _, inScanned := b.scanned[port]; !inScanned {
			delete(b.manualPorts, port)
		}
		b.closeServerPortConnsLocked(port)
	}
	payload := b.encodeWireStateLocked()
	b.mu.Unlock()

	b.broadcastSSE(payload)
	b.notifyUI()
}

func (b *BridgeService) SetDownloadsShared(shared bool) {
	b.mu.Lock()
	wasShared := b.downloadsShared
	b.downloadsShared = shared
	payload := b.encodeWireStateLocked()
	b.mu.Unlock()

	if shared && !wasShared {
		b.dlSync.CaptureBaseline()
	}
	b.broadcastSSE(payload)
	b.notifyUI()
}

func (b *BridgeService) encodeWireStateLocked() []byte {
	ports := make([]ScannedPort, 0, len(b.sharedSet))
	for port := range b.sharedSet {
		if sp, ok := b.scanned[port]; ok {
			ports = append(ports, sp)
		} else {
			ports = append(ports, ScannedPort{
				Port:        port,
				ProcessName: b.manualPorts[port],
			})
		}
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })

	ws := BridgeWireState{
		ServerName:      b.serverName,
		DownloadsShared: b.downloadsShared,
		SharedPorts:     ports,
		Timestamp:       time.Now().UnixMilli(),
	}
	raw, _ := json.Marshal(ws)
	return raw
}

func (b *BridgeService) broadcastSSE(jsonBytes []byte) {
	b.mu.Lock()
	clients := make([]chan []byte, 0, len(b.sseClients))
	for ch := range b.sseClients {
		clients = append(clients, ch)
	}
	b.mu.Unlock()

	for _, ch := range clients {
		select {
		case ch <- jsonBytes:
		default:
		}
	}
}

func (b *BridgeService) handleBridgeState(w http.ResponseWriter, _ *http.Request) {
	b.mu.Lock()
	payload := b.encodeWireStateLocked()
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(payload)
}

func (b *BridgeService) handleBridgeSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan []byte, 8)
	b.mu.Lock()
	b.sseClients[ch] = struct{}{}
	initial := b.encodeWireStateLocked()
	b.mu.Unlock()
	b.notifyUI()

	defer func() {
		b.mu.Lock()
		if _, exists := b.sseClients[ch]; exists {
			delete(b.sseClients, ch)
			close(ch)
		}
		b.mu.Unlock()
		b.notifyUI()
	}()

	_, _ = fmt.Fprintf(w, "data: %s\n\n", initial)
	flusher.Flush()

	keepAlive := time.NewTicker(12 * time.Second)
	defer keepAlive.Stop()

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
		case <-keepAlive.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func dialLocalTarget(port int) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 1200*time.Millisecond)
	if err == nil {
		return conn, nil
	}
	return net.DialTimeout("tcp6", fmt.Sprintf("[::1]:%d", port), 1200*time.Millisecond)
}

func (b *BridgeService) handleBridgeTunnel(w http.ResponseWriter, r *http.Request) {
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port <= 0 || port > 65535 {
		http.Error(w, "invalid port", http.StatusBadRequest)
		return
	}

	b.mu.Lock()
	allowed := b.sharedSet[port]
	counter := b.srvTunnels[port]
	if counter == nil {
		counter = &atomic.Int64{}
		b.srvTunnels[port] = counter
	}
	b.mu.Unlock()

	if !allowed {
		http.Error(w, "port not shared", http.StatusForbidden)
		return
	}

	targetConn, err := dialLocalTarget(port)
	if err != nil {
		http.Error(w, "target unreachable", http.StatusBadGateway)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = targetConn.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}

	clientConn, clientBuf, err := hj.Hijack()
	if err != nil {
		_ = targetConn.Close()
		return
	}

	_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	b.mu.Lock()
	if b.srvConns[port] == nil {
		b.srvConns[port] = make(map[net.Conn]struct{})
	}
	b.srvConns[port][clientConn] = struct{}{}
	b.srvConns[port][targetConn] = struct{}{}
	b.mu.Unlock()

	counter.Add(1)
	b.notifyUI()

	defer func() {
		_ = clientConn.Close()
		_ = targetConn.Close()
		b.mu.Lock()
		if m := b.srvConns[port]; m != nil {
			delete(m, clientConn)
			delete(m, targetConn)
		}
		b.mu.Unlock()
		counter.Add(-1)
		b.notifyUI()
	}()

	if buffered := clientBuf.Reader.Buffered(); buffered > 0 {
		peek, _ := clientBuf.Reader.Peek(buffered)
		if len(peek) > 0 {
			_, _ = targetConn.Write(peek)
		}
	}

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(targetConn, clientConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(clientConn, targetConn)
		done <- struct{}{}
	}()
	<-done
}

func (b *BridgeService) closeServerPortConnsLocked(port int) {
	if conns, ok := b.srvConns[port]; ok {
		for c := range conns {
			_ = c.Close()
		}
		delete(b.srvConns, port)
	}
}

// ==================== SHARED DOWNLOADS ENDPOINTS ====================

func (b *BridgeService) isDownloadsAllowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.downloadsShared
}

func (b *BridgeService) ListLocalDownloads() ([]SharedFileItem, error) {
	entries, err := os.ReadDir(b.downloadsDir)
	if err != nil {
		return nil, err
	}
	items := make([]SharedFileItem, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".crdownload") || strings.HasSuffix(name, ".part") {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		items = append(items, SharedFileItem{
			Name:    name,
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ModTime > items[j].ModTime })
	return items, nil
}

func (b *BridgeService) handlePeerDownloadsList(w http.ResponseWriter, _ *http.Request) {
	if !b.isDownloadsAllowed() {
		http.Error(w, "downloads sharing disabled", http.StatusForbidden)
		return
	}
	items, err := b.ListLocalDownloads()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(items)
}

func (b *BridgeService) handlePeerDownloadsFile(w http.ResponseWriter, r *http.Request) {
	if !b.isDownloadsAllowed() {
		http.Error(w, "downloads sharing disabled", http.StatusForbidden)
		return
	}
	name := filepath.Base(r.URL.Query().Get("name"))
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	target := filepath.Join(b.downloadsDir, name)
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	http.ServeFile(w, r, target)
}

func uniqueDownloadDestination(dir, rawName string) string {
	baseName := filepath.Base(rawName)
	if baseName == "" || baseName == "." || baseName == ".." {
		baseName = fmt.Sprintf("transfer-%d.bin", time.Now().Unix())
	}
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	candidate := filepath.Join(dir, baseName)
	for i := 1; i < 1000; i++ {
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
	}
	return candidate
}

func (b *BridgeService) handlePeerDownloadsUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !b.isDownloadsAllowed() {
		http.Error(w, "downloads sharing disabled", http.StatusForbidden)
		return
	}
	name := filepath.Base(r.URL.Query().Get("name"))
	mtimeMs, _ := strconv.ParseInt(r.URL.Query().Get("mtime"), 10, 64)

	savedAs, err := b.dlSync.SaveIncomingFile(name, mtimeMs, r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"savedAs": savedAs,
	})
}

// ==================== CLIENT MODE ====================

func (b *BridgeService) startClientLoop(remoteHost string, bridgePort int) {
	ctx, cancel := context.WithCancel(context.Background())
	b.mu.Lock()
	b.clientCancel = cancel
	b.mu.Unlock()

	go func() {
		client := &http.Client{Timeout: 0}
		for {
			if ctx.Err() != nil {
				return
			}
			b.consumeRemoteSSE(ctx, client, remoteHost, bridgePort)

			b.mu.Lock()
			if b.dlSyncCancel != nil {
				b.dlSyncCancel()
				b.dlSyncCancel = nil
			}
			if b.controlConnected || len(b.remoteShared) > 0 || b.remoteDownloadsOn {
				b.controlConnected = false
				b.remoteDownloadsOn = false
				b.remoteShared = make(map[int]ScannedPort)
				b.syncClientListenersLocked()
				b.mu.Unlock()
				b.notifyUI()
			} else {
				b.mu.Unlock()
			}

			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

func (b *BridgeService) consumeRemoteSSE(ctx context.Context, client *http.Client, host string, port int) {
	sseURL := fmt.Sprintf("http://%s/bridge/events", net.JoinHostPort(host, strconv.Itoa(port)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sseURL, nil)
	if err != nil {
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}

	b.mu.Lock()
	b.controlConnected = true
	b.mu.Unlock()
	b.notifyUI()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		rawJSON := strings.TrimPrefix(line, "data: ")
		var ws BridgeWireState
		if err := json.Unmarshal([]byte(rawJSON), &ws); err != nil {
			continue
		}
		b.applyWireState(ws)
	}
}

func (b *BridgeService) applyWireState(ws BridgeWireState) {
	nextRemote := make(map[int]ScannedPort, len(ws.SharedPorts))
	for _, sp := range ws.SharedPorts {
		if sp.Port > 0 && sp.Port <= 65535 {
			nextRemote[sp.Port] = sp
		}
	}

	b.mu.Lock()
	wasDlOn := b.remoteDownloadsOn
	b.remoteServerName = ws.ServerName
	b.remoteDownloadsOn = ws.DownloadsShared
	host := b.remoteHost
	port := b.bridgePort
	if ws.DownloadsShared && !wasDlOn && b.dlSyncCancel == nil && host != "" {
		dlCtx, dlCancel := context.WithCancel(context.Background())
		b.dlSyncCancel = dlCancel
		go b.startClientDownloadsSyncLoop(dlCtx, host, port)
	} else if !ws.DownloadsShared && b.dlSyncCancel != nil {
		b.dlSyncCancel()
		b.dlSyncCancel = nil
	}
	// Reset user-disconnect flag if server unshared a port so re-sharing auto-connects again
	for p := range b.userDisconnected {
		if _, stillShared := nextRemote[p]; !stillShared {
			delete(b.userDisconnected, p)
		}
	}
	b.remoteShared = nextRemote
	b.syncClientListenersLocked()
	b.mu.Unlock()

	b.notifyUI()
}

func (b *BridgeService) SetClientPortDisconnected(port int, disconnected bool) {
	b.mu.Lock()
	if disconnected {
		b.userDisconnected[port] = true
	} else {
		delete(b.userDisconnected, port)
	}
	b.syncClientListenersLocked()
	b.mu.Unlock()
	b.notifyUI()
}

func (b *BridgeService) syncClientListenersLocked() {
	for port, cl := range b.clientListeners {
		_, stillShared := b.remoteShared[port]
		if !stillShared || b.userDisconnected[port] {
			b.closeClientListenerLocked(port, cl)
			delete(b.clientListeners, port)
		} else {
			cl.procName = b.remoteShared[port].ProcessName
		}
	}

	for port, sp := range b.remoteShared {
		if b.userDisconnected[port] {
			continue
		}
		existing, ok := b.clientListeners[port]
		if !ok || existing.ln == nil {
			cl := &clientLocalListener{
				port:     port,
				procName: sp.ProcessName,
				conns:    make(map[net.Conn]struct{}),
			}
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				cl.errText = err.Error()
				b.clientListeners[port] = cl
				continue
			}
			cl.ln = ln
			b.clientListeners[port] = cl
			go b.acceptClientLoop(cl, b.remoteHost, b.bridgePort)
		}
	}
}

func (b *BridgeService) closeClientListenerLocked(_ int, cl *clientLocalListener) {
	if cl.ln != nil {
		_ = cl.ln.Close()
		cl.ln = nil
	}
	cl.connsMu.Lock()
	for c := range cl.conns {
		_ = c.Close()
	}
	cl.conns = make(map[net.Conn]struct{})
	cl.connsMu.Unlock()
}

func (b *BridgeService) acceptClientLoop(cl *clientLocalListener, remoteHost string, bridgePort int) {
	for {
		localConn, err := cl.ln.Accept()
		if err != nil {
			return
		}
		go b.bridgeSingleClientConn(cl, localConn, remoteHost, bridgePort)
	}
}

func (b *BridgeService) bridgeSingleClientConn(cl *clientLocalListener, localConn net.Conn, remoteHost string, bridgePort int) {
	remoteAddr := net.JoinHostPort(remoteHost, strconv.Itoa(bridgePort))
	remoteConn, err := net.DialTimeout("tcp", remoteAddr, 3*time.Second)
	if err != nil {
		_ = localConn.Close()
		return
	}

	reqLine := fmt.Sprintf("GET /bridge/tunnel?port=%d HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\n\r\n", cl.port, remoteAddr)
	if _, err := remoteConn.Write([]byte(reqLine)); err != nil {
		_ = remoteConn.Close()
		_ = localConn.Close()
		return
	}

	br := bufio.NewReader(remoteConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		_ = remoteConn.Close()
		_ = localConn.Close()
		return
	}
	// Drain remaining HTTP response headers until blank line
	for {
		hdr, err := br.ReadString('\n')
		if err != nil {
			_ = remoteConn.Close()
			_ = localConn.Close()
			return
		}
		if hdr == "\r\n" || hdr == "\n" {
			break
		}
	}

	cl.connsMu.Lock()
	cl.conns[localConn] = struct{}{}
	cl.conns[remoteConn] = struct{}{}
	cl.connsMu.Unlock()

	cl.activeCount.Add(1)
	b.notifyUI()

	defer func() {
		_ = localConn.Close()
		_ = remoteConn.Close()
		cl.connsMu.Lock()
		delete(cl.conns, localConn)
		delete(cl.conns, remoteConn)
		cl.connsMu.Unlock()
		cl.activeCount.Add(-1)
		b.notifyUI()
	}()

	if buffered := br.Buffered(); buffered > 0 {
		peek, _ := br.Peek(buffered)
		if len(peek) > 0 {
			_, _ = localConn.Write(peek)
		}
	}

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(remoteConn, localConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(localConn, remoteConn)
		done <- struct{}{}
	}()
	<-done
}

// ==================== CLIENT DOWNLOADS PROXY HELPERS ====================

func (b *BridgeService) FetchRemoteDownloadsList() ([]SharedFileItem, error) {
	b.mu.Lock()
	host := b.remoteHost
	port := b.bridgePort
	b.mu.Unlock()
	if host == "" {
		return nil, fmt.Errorf("未配置 Server 地址")
	}
	client := &http.Client{Timeout: 4 * time.Second}
	u := fmt.Sprintf("http://%s/bridge/downloads/list", net.JoinHostPort(host, strconv.Itoa(port)))
	resp, err := client.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(body)))
	}
	var items []SharedFileItem
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return nil, err
	}
	return items, nil
}

func (b *BridgeService) PullRemoteFileToLocalDownloads(name string) (string, error) {
	b.mu.Lock()
	host := b.remoteHost
	port := b.bridgePort
	b.mu.Unlock()
	if host == "" {
		return "", fmt.Errorf("未配置 Server 地址")
	}

	u := fmt.Sprintf(
		"http://%s/bridge/downloads/file?name=%s",
		net.JoinHostPort(host, strconv.Itoa(port)),
		url.QueryEscape(name),
	)
	resp, err := http.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("下载失败: %s", strings.TrimSpace(string(body)))
	}

	dest := uniqueDownloadDestination(b.downloadsDir, name)
	tmp := dest + ".part"
	fp, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(fp, resp.Body)
	_ = fp.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return "", copyErr
	}
	if err := os.Rename(tmp, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func (b *BridgeService) PushStreamToRemoteDownloads(name string, body io.Reader) (string, error) {
	b.mu.Lock()
	host := b.remoteHost
	port := b.bridgePort
	b.mu.Unlock()
	if host == "" {
		return "", fmt.Errorf("未配置 Server 地址")
	}
	u := fmt.Sprintf(
		"http://%s/bridge/downloads/upload?name=%s",
		net.JoinHostPort(host, strconv.Itoa(port)),
		url.QueryEscape(filepath.Base(name)),
	)
	req, err := http.NewRequest(http.MethodPost, u, body)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("上传失败: %s", strings.TrimSpace(string(msg)))
	}
	var out struct {
		SavedAs string `json:"savedAs"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.SavedAs, nil
}

// ==================== SNAPSHOT FOR UI ====================

func (b *BridgeService) Snapshot() BridgeSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()

	syncedCount, lastFile := b.dlSync.Stats()
	snap := BridgeSnapshot{
		Role:              b.role,
		BridgePort:        b.bridgePort,
		ConnectedClients:  len(b.sseClients),
		ControlConnected:  b.controlConnected,
		RemoteServerName:  b.remoteServerName,
		RemoteHost:        b.remoteHost,
		DownloadsShared:   b.downloadsShared,
		RemoteDownloadsOn: b.remoteDownloadsOn,
		SyncedFilesCount:  syncedCount,
		LastSyncedFile:    lastFile,
		SharedPorts:       []ServerPortItem{},
		DetectedPorts:     []ServerPortItem{},
		ClientPorts:       []ClientPortItem{},
	}

	if b.role == "server" {
		allPorts := make(map[int]bool)
		for p := range b.scanned {
			allPorts[p] = true
		}
		for p := range b.manualPorts {
			allPorts[p] = true
		}
		sorted := make([]int, 0, len(allPorts))
		for p := range allPorts {
			sorted = append(sorted, p)
		}
		sort.Ints(sorted)

		for _, p := range sorted {
			sp, inScanned := b.scanned[p]
			procName := sp.ProcessName
			if !inScanned {
				procName = b.manualPorts[p]
			}
			var active int64
			if c := b.srvTunnels[p]; c != nil {
				active = c.Load()
			}
			item := ServerPortItem{
				Port:          p,
				PID:           sp.PID,
				ProcessName:   procName,
				Shared:        b.sharedSet[p],
				Manual:        !inScanned,
				ActiveTunnels: active,
			}
			if item.Shared {
				snap.SharedPorts = append(snap.SharedPorts, item)
			} else {
				snap.DetectedPorts = append(snap.DetectedPorts, item)
			}
		}
	} else if b.role == "client" {
		sorted := make([]int, 0, len(b.remoteShared))
		for p := range b.remoteShared {
			sorted = append(sorted, p)
		}
		sort.Ints(sorted)

		for _, p := range sorted {
			sp := b.remoteShared[p]
			ci := ClientPortItem{
				Port:               p,
				ProcessName:        sp.ProcessName,
				DisconnectedByUser: b.userDisconnected[p],
			}
			if cl, ok := b.clientListeners[p]; ok {
				ci.Listening = cl.ln != nil
				ci.ErrorText = cl.errText
				ci.ActiveTunnels = cl.activeCount.Load()
			}
			snap.ClientPorts = append(snap.ClientPorts, ci)
		}
		// Active/connected ports pinned above manually disconnected ones
		sort.SliceStable(snap.ClientPorts, func(i, j int) bool {
			if snap.ClientPorts[i].DisconnectedByUser != snap.ClientPorts[j].DisconnectedByUser {
				return !snap.ClientPorts[i].DisconnectedByUser
			}
			return snap.ClientPorts[i].Port < snap.ClientPorts[j].Port
		})
	}

	return snap
}
