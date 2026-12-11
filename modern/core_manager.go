package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type CoreConfig struct {
	Mode          string `json:"mode"`          // "server" | "client"
	ComputerName  string `json:"computerName"`  // e.g. "mac.local"
	RemoteHost    string `json:"remoteHost"`    // client target IP/host
	PeerName      string `json:"peerName"`      // server linked client name, e.g. "DESKTOP-NOS3UIK"
	PeerDirection string `json:"peerDirection"` // "up" | "down" | "left" | "right"
	CorePort      int    `json:"corePort"`      // default 24800
}

type CoreStatus struct {
	Running       bool       `json:"running"`
	ManagedByUs   bool       `json:"managedByUs"`
	UsingService  bool       `json:"usingService"`
	CoreBinary    string     `json:"coreBinary"`
	Config        CoreConfig `json:"config"`
	LocalIPs      []string   `json:"localIPs"`
	Logs          []string   `json:"logs"`
	Platform      string     `json:"platform"`
	DownloadsPath string     `json:"downloadsPath"`
}

type CoreManager struct {
	mu          sync.Mutex
	cmd         *exec.Cmd
	logs        []string
	configDir   string
	confPath    string
	srvConfPath string
	downloads   string
	onChange    func()
}

func NewCoreManager(onChange func()) *CoreManager {
	home, _ := os.UserHomeDir()
	var cfgDir string
	if runtime.GOOS == "windows" {
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		cfgDir = filepath.Join(appData, "Deskflow")
	} else if runtime.GOOS == "darwin" {
		cfgDir = filepath.Join(home, "Library", "Deskflow")
	} else {
		cfgDir = filepath.Join(home, ".config", "Deskflow")
	}
	_ = os.MkdirAll(cfgDir, 0o755)

	dlDir := filepath.Join(home, "Downloads")
	_ = os.MkdirAll(dlDir, 0o755)

	return &CoreManager{
		configDir:   cfgDir,
		confPath:    filepath.Join(cfgDir, "Deskflow.conf"),
		srvConfPath: filepath.Join(cfgDir, "deskflow-server.conf"),
		downloads:   dlDir,
		onChange:    onChange,
	}
}

func (m *CoreManager) DownloadsDir() string {
	return m.downloads
}

func (m *CoreManager) findCoreBinary() string {
	exe, _ := os.Executable()
	exeDir := filepath.Dir(exe)
	if runtime.GOOS == "windows" {
		candidates := []string{
			filepath.Join(exeDir, "deskflow-core.exe"),
			`C:\Program Files\Deskflow\deskflow-core.exe`,
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
		return `C:\Program Files\Deskflow\deskflow-core.exe`
	}
	candidates := []string{
		filepath.Join(exeDir, "deskflow-core"),
		"/Applications/Deskflow.app/Contents/MacOS/deskflow-core",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return "/Applications/Deskflow.app/Contents/MacOS/deskflow-core"
}

func (m *CoreManager) appendLog(line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	m.logs = append(m.logs, line)
	if len(m.logs) > 200 {
		m.logs = m.logs[len(m.logs)-200:]
	}
}

func (m *CoreManager) ReadConfig() CoreConfig {
	host, _ := os.Hostname()
	cfg := CoreConfig{
		Mode:          "server",
		ComputerName:  host,
		PeerDirection: "up",
		CorePort:      24800,
	}
	if runtime.GOOS == "windows" {
		cfg.Mode = "client"
	}

	data, err := os.ReadFile(m.confPath)
	if err == nil {
		section := ""
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
				section = strings.ToLower(line[1 : len(line)-1])
				continue
			}
			eq := strings.IndexByte(line, '=')
			if eq <= 0 {
				continue
			}
			k := strings.TrimSpace(line[:eq])
			v := strings.TrimSpace(line[eq+1:])
			switch section {
			case "core":
				switch k {
				case "computerName":
					if v != "" {
						cfg.ComputerName = v
					}
				case "coreMode":
					// Deskflow Qt enum: 1 = Client, 2 = Server (or string)
					if v == "1" || strings.EqualFold(v, "client") {
						cfg.Mode = "client"
					} else if v == "2" || strings.EqualFold(v, "server") {
						cfg.Mode = "server"
					}
				case "port":
					if p, err := strconv.Atoi(v); err == nil && p > 0 && p < 65535 {
						cfg.CorePort = p
					}
				}
			case "client":
				if k == "remoteHost" && v != "" {
					cfg.RemoteHost = v
				}
			}
		}
	}

	// Parse deskflow-server.conf for peer name & direction
	if srvData, err := os.ReadFile(m.srvConfPath); err == nil {
		m.parseServerLinks(string(srvData), cfg.ComputerName, &cfg)
	}
	return cfg
}

func (m *CoreManager) parseServerLinks(content, selfName string, cfg *CoreConfig) {
	inLinks := false
	currentHost := ""
	reDir := regexp.MustCompile(`^(up|down|left|right)\s*=\s*(.+)$`)
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "section: links" {
			inLinks = true
			continue
		}
		if inLinks && line == "end" {
			break
		}
		if !inLinks || line == "" {
			continue
		}
		if strings.HasSuffix(line, ":") {
			currentHost = strings.TrimSpace(strings.TrimSuffix(line, ":"))
			if currentHost != "" && !strings.EqualFold(currentHost, selfName) && cfg.PeerName == "" {
				cfg.PeerName = currentHost
			}
			continue
		}
		if strings.EqualFold(currentHost, selfName) {
			if match := reDir.FindStringSubmatch(line); len(match) == 3 {
				cfg.PeerDirection = match[1]
				cfg.PeerName = strings.TrimSpace(match[2])
			}
		}
	}
}

func oppositeDirection(dir string) string {
	switch dir {
	case "up":
		return "down"
	case "down":
		return "up"
	case "left":
		return "right"
	case "right":
		return "left"
	default:
		return "down"
	}
}

func (m *CoreManager) SaveConfig(next CoreConfig) error {
	cur := m.ReadConfig()
	if next.Mode == "server" || next.Mode == "client" {
		cur.Mode = next.Mode
	}
	if strings.TrimSpace(next.ComputerName) != "" {
		cur.ComputerName = strings.TrimSpace(next.ComputerName)
	}
	cur.RemoteHost = strings.TrimSpace(next.RemoteHost)
	if strings.TrimSpace(next.PeerName) != "" {
		cur.PeerName = strings.TrimSpace(next.PeerName)
	}
	if next.PeerDirection == "up" || next.PeerDirection == "down" || next.PeerDirection == "left" || next.PeerDirection == "right" {
		cur.PeerDirection = next.PeerDirection
	}
	if next.CorePort > 0 && next.CorePort < 65535 {
		cur.CorePort = next.CorePort
	}

	modeNum := "2"
	if cur.Mode == "client" {
		modeNum = "1"
	}

	// Update INI keys while preserving existing sections (TLS, modifiers, etc.)
	updates := map[string]map[string]string{
		"core": {
			"computerName": cur.ComputerName,
			"coreMode":     modeNum,
			"port":         strconv.Itoa(cur.CorePort),
		},
		"client": {
			"remoteHost": cur.RemoteHost,
		},
		"server": {
			"externalConfig":     "true",
			"externalConfigFile": filepath.ToSlash(m.srvConfPath),
		},
	}

	if err := updateIniFile(m.confPath, updates); err != nil {
		return err
	}

	if cur.Mode == "server" && cur.PeerName != "" {
		opp := oppositeDirection(cur.PeerDirection)
		srvText := fmt.Sprintf(
			"section: screens\n\t%s:\n\t%s:\nend\n\nsection: links\n\t%s:\n\t\t%s = %s\n\t%s:\n\t\t%s = %s\nend\n\nsection: options\nend\n",
			cur.ComputerName, cur.PeerName,
			cur.PeerName, opp, cur.ComputerName,
			cur.ComputerName, cur.PeerDirection, cur.PeerName,
		)
		if err := os.WriteFile(m.srvConfPath, []byte(srvText), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func updateIniFile(path string, updates map[string]map[string]string) error {
	existing, _ := os.ReadFile(path)
	lines := strings.Split(string(existing), "\n")

	written := make(map[string]map[string]bool)
	for sec := range updates {
		written[sec] = make(map[string]bool)
	}

	var out []string
	curSec := ""
	flushMissingForSection := func(sec string) {
		if kv, ok := updates[sec]; ok {
			for k, v := range kv {
				if !written[sec][k] {
					out = append(out, fmt.Sprintf("%s=%s", k, v))
					written[sec][k] = true
				}
			}
		}
	}

	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if curSec != "" {
				flushMissingForSection(curSec)
			}
			curSec = strings.ToLower(trimmed[1 : len(trimmed)-1])
			out = append(out, trimmed)
			continue
		}
		if curSec != "" {
			if eq := strings.IndexByte(trimmed, '='); eq > 0 {
				k := strings.TrimSpace(trimmed[:eq])
				if kv, ok := updates[curSec]; ok {
					if newVal, exists := kv[k]; exists {
						out = append(out, fmt.Sprintf("%s=%s", k, newVal))
						written[curSec][k] = true
						continue
					}
				}
			}
		}
		out = append(out, strings.TrimRight(raw, "\r"))
	}
	if curSec != "" {
		flushMissingForSection(curSec)
	}

	for sec, kv := range updates {
		missingAny := false
		for k := range kv {
			if !written[sec][k] {
				missingAny = true
				break
			}
		}
		if missingAny {
			out = append(out, "", fmt.Sprintf("[%s]", sec))
			flushMissingForSection(sec)
		}
	}

	return os.WriteFile(path, []byte(strings.Join(out, "\n")), 0o644)
}

func (m *CoreManager) isExternalCoreRunning() (bool, bool) {
	if runtime.GOOS == "windows" {
		out, err := runHiddenCmd("tasklist", "/FI", "IMAGENAME eq deskflow-core.exe", "/NH").Output()
		coreAlive := err == nil && strings.Contains(strings.ToLower(string(out)), "deskflow-core.exe")
		srvOut, _ := runHiddenCmd("sc", "query", "Deskflow").Output()
		svcRunning := strings.Contains(string(srvOut), "RUNNING")
		return coreAlive, svcRunning
	}
	err := exec.Command("pgrep", "-x", "deskflow-core").Run()
	return err == nil, false
}

func (m *CoreManager) StartCore() error {
	cfg := m.ReadConfig()
	coreBin := m.findCoreBinary()

	if runtime.GOOS == "windows" {
		_, svcRunning := m.isExternalCoreRunning()
		if svcRunning {
			// Stop Windows service so user-session managed process runs cleanly with live logs
			_ = runHiddenCmd("net", "stop", "Deskflow").Run()
			time.Sleep(400 * time.Millisecond)
		}
		_ = runHiddenCmd("taskkill", "/F", "/IM", "deskflow-core.exe").Run()
	} else {
		_ = exec.Command("pkill", "-x", "deskflow-core").Run()
		time.Sleep(250 * time.Millisecond)
	}

	m.mu.Lock()
	if m.cmd != nil && m.cmd.Process != nil {
		_ = m.cmd.Process.Kill()
		m.cmd = nil
	}

	args := []string{cfg.Mode, "--settings", m.confPath}
	cmd := runHiddenCmd(coreBin, args...)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	if err := cmd.Start(); err != nil {
		m.mu.Unlock()
		return err
	}
	m.cmd = cmd
	m.mu.Unlock()

	m.appendLog(fmt.Sprintf("[studio] started %s %s", filepath.Base(coreBin), strings.Join(args, " ")))

	streamReader := func(r *bufio.Scanner) {
		for r.Scan() {
			m.appendLog(r.Text())
		}
	}
	if stdout != nil {
		go streamReader(bufio.NewScanner(stdout))
	}
	if stderr != nil {
		go streamReader(bufio.NewScanner(stderr))
	}

	go func() {
		_ = cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
		}
		m.mu.Unlock()
		m.appendLog("[studio] deskflow-core exited")
		if m.onChange != nil {
			m.onChange()
		}
	}()

	if m.onChange != nil {
		m.onChange()
	}
	return nil
}

func (m *CoreManager) StopCore() {
	m.mu.Lock()
	cmd := m.cmd
	m.cmd = nil
	m.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if runtime.GOOS == "windows" {
		_ = runHiddenCmd("net", "stop", "Deskflow").Run()
		_ = runHiddenCmd("taskkill", "/F", "/IM", "deskflow-core.exe").Run()
	} else {
		_ = exec.Command("pkill", "-x", "deskflow-core").Run()
	}
	m.appendLog("[studio] stopped deskflow-core")
	if m.onChange != nil {
		m.onChange()
	}
}

func (m *CoreManager) Status() CoreStatus {
	cfg := m.ReadConfig()
	extRunning, svcRunning := m.isExternalCoreRunning()

	m.mu.Lock()
	managed := m.cmd != nil
	logsCopy := append([]string(nil), m.logs...)
	m.mu.Unlock()

	return CoreStatus{
		Running:       managed || extRunning,
		ManagedByUs:   managed,
		UsingService:  svcRunning,
		CoreBinary:    m.findCoreBinary(),
		Config:        cfg,
		LocalIPs:      localIPv4Addresses(),
		Logs:          logsCopy,
		Platform:      runtime.GOOS,
		DownloadsPath: m.downloads,
	}
}

func localIPv4Addresses() []string {
	var ips []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			if v4 := ip.To4(); v4 != nil && !v4.IsLinkLocalUnicast() {
				ips = append(ips, v4.String())
			}
		}
	}
	return ips
}
