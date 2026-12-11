package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type syncedFileRecord struct {
	size    int64
	modTime int64 // UnixMilli
}

type DownloadsAutoSync struct {
	mu           sync.Mutex
	downloadsDir string
	baseline     map[string]syncedFileRecord // snapshot of pre-existing files when sharing starts
	knownSynced  map[string]syncedFileRecord // files already transferred so we never echo them back
	inFlight     map[string]bool
	lastSynced   string
	syncedCount  int
	onActivity   func()
}

func NewDownloadsAutoSync(downloadsDir string, onActivity func()) *DownloadsAutoSync {
	return &DownloadsAutoSync{
		downloadsDir: downloadsDir,
		baseline:     make(map[string]syncedFileRecord),
		knownSynced:  make(map[string]syncedFileRecord),
		inFlight:     make(map[string]bool),
		onActivity:   onActivity,
	}
}

func isTempDownloadName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~$") {
		return true
	}
	lower := strings.ToLower(name)
	for _, suffix := range []string{
		".crdownload", ".part", ".tmp", ".download", ".partial", ".opdownload",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func scanRegularDownloads(dir string) map[string]syncedFileRecord {
	res := make(map[string]syncedFileRecord)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return res
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if isTempDownloadName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		res[name] = syncedFileRecord{
			size:    info.Size(),
			modTime: info.ModTime().UnixMilli(),
		}
	}
	return res
}

// CaptureBaseline records existing files at the moment sharing is turned on,
// so old installers/files are not mass-copied across machines.
func (s *DownloadsAutoSync) CaptureBaseline() {
	snap := scanRegularDownloads(s.downloadsDir)
	s.mu.Lock()
	s.baseline = snap
	s.knownSynced = make(map[string]syncedFileRecord)
	s.inFlight = make(map[string]bool)
	s.mu.Unlock()
}

func (s *DownloadsAutoSync) Stats() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncedCount, s.lastSynced
}

func (s *DownloadsAutoSync) MarkReceived(name string, size int64, modTimeMs int64) {
	s.mu.Lock()
	rec := syncedFileRecord{size: size, modTime: modTimeMs}
	s.knownSynced[name] = rec
	s.baseline[name] = rec
	s.lastSynced = name
	s.syncedCount++
	s.mu.Unlock()
	if s.onActivity != nil {
		s.onActivity()
	}
}

// SaveIncomingFile writes a streamed file atomically into Downloads, preserving ModTime and avoiding duplicates.
func (s *DownloadsAutoSync) SaveIncomingFile(rawName string, modTimeMs int64, r io.Reader) (string, error) {
	name := filepath.Base(rawName)
	if name == "" || name == "." || name == ".." || isTempDownloadName(name) {
		return "", fmt.Errorf("invalid filename")
	}

	s.mu.Lock()
	s.inFlight[name] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.inFlight, name)
		s.mu.Unlock()
	}()

	dest := filepath.Join(s.downloadsDir, name)
	tmp := filepath.Join(s.downloadsDir, fmt.Sprintf(".dfsync-%d-%s.part", time.Now().UnixNano(), name))

	fp, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	written, copyErr := io.Copy(fp, r)
	closeErr := fp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return "", copyErr
		}
		return "", closeErr
	}

	// If destination already exists with identical size, avoid creating noisy duplicates
	if st, err := os.Stat(dest); err == nil && !st.IsDir() {
		if st.Size() == written {
			_ = os.Remove(tmp)
			if modTimeMs <= 0 {
				modTimeMs = st.ModTime().UnixMilli()
			}
			s.MarkReceived(name, written, modTimeMs)
			return name, nil
		}
		dest = uniqueDownloadDestination(s.downloadsDir, name)
		name = filepath.Base(dest)
	}

	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}

	if modTimeMs > 0 {
		mt := time.UnixMilli(modTimeMs)
		_ = os.Chtimes(dest, mt, mt)
	} else if st, err := os.Stat(dest); err == nil {
		modTimeMs = st.ModTime().UnixMilli()
	}

	s.MarkReceived(name, written, modTimeMs)
	return name, nil
}

// ChangedLocalFiles returns files newly created or modified after baseline that weren't received from peer.
func (s *DownloadsAutoSync) ChangedLocalFiles() []SharedFileItem {
	current := scanRegularDownloads(s.downloadsDir)
	nowMs := time.Now().UnixMilli()

	s.mu.Lock()
	defer s.mu.Unlock()

	var changed []SharedFileItem
	for name, cur := range current {
		if s.inFlight[name] {
			continue
		}
		// Wait briefly after last write (~600ms) so browser finished flushing/renaming
		if nowMs-cur.modTime < 600 {
			continue
		}
		if ks, ok := s.knownSynced[name]; ok && ks.size == cur.size && ks.modTime == cur.modTime {
			continue
		}
		if base, ok := s.baseline[name]; ok && base.size == cur.size && base.modTime == cur.modTime {
			continue
		}
		changed = append(changed, SharedFileItem{
			Name:    name,
			Size:    cur.size,
			ModTime: cur.modTime,
		})
	}
	return changed
}

// RunClientSyncLoop runs on the Windows Client while Server has Downloads sharing enabled:
// 1) Any new download saved in Client's local Downloads is automatically uploaded to Server's ~/Downloads
//    (while remaining in Client's Downloads so Client can immediately open & use it).
// 2) Any new file placed into Server's ~/Downloads after sharing started is automatically pulled to Client's Downloads.
func (b *BridgeService) startClientDownloadsSyncLoop(ctx context.Context, remoteHost string, bridgePort int) {
	b.dlSync.CaptureBaseline()

	// Record server's initial file list as baseline so we only auto-pull files added on Server after sharing started
	serverBaseline := make(map[string]syncedFileRecord)
	if initList, err := b.FetchRemoteDownloadsList(); err == nil {
		for _, item := range initList {
			serverBaseline[item.Name] = syncedFileRecord{size: item.Size, modTime: item.ModTime}
		}
	}

	httpClient := &http.Client{Timeout: 0}
	addr := net.JoinHostPort(remoteHost, strconv.Itoa(bridgePort))

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.mu.Lock()
			active := b.controlConnected && b.remoteDownloadsOn
			b.mu.Unlock()
			if !active {
				continue
			}

			// A) Client -> Server: push newly downloaded files on Client straight to Server's Downloads
			localChanges := b.dlSync.ChangedLocalFiles()
			for _, item := range localChanges {
				if ctx.Err() != nil {
					return
				}
				fullPath := filepath.Join(b.downloadsDir, item.Name)
				fp, err := os.Open(fullPath)
				if err != nil {
					continue
				}
				u := fmt.Sprintf(
					"http://%s/bridge/downloads/upload?name=%s&mtime=%d",
					addr,
					url.QueryEscape(item.Name),
					item.ModTime,
				)
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, fp)
				if err != nil {
					_ = fp.Close()
					continue
				}
				resp, err := httpClient.Do(req)
				_ = fp.Close()
				if err != nil {
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					b.dlSync.MarkReceived(item.Name, item.Size, item.ModTime)
					serverBaseline[item.Name] = syncedFileRecord{size: item.Size, modTime: item.ModTime}
				}
			}

			// B) Server -> Client: pull any newly created/updated files from Server's Downloads to Client
			remoteList, err := b.FetchRemoteDownloadsList()
			if err != nil {
				continue
			}
			nowMs := time.Now().UnixMilli()
			for _, rItem := range remoteList {
				if ctx.Err() != nil {
					return
				}
				if nowMs-rItem.ModTime < 600 {
					continue
				}
				if base, ok := serverBaseline[rItem.Name]; ok && base.size == rItem.Size && base.modTime == rItem.ModTime {
					continue
				}
				// Check if local already has identical file
				localPath := filepath.Join(b.downloadsDir, rItem.Name)
				if st, err := os.Stat(localPath); err == nil && !st.IsDir() && st.Size() == rItem.Size {
					serverBaseline[rItem.Name] = syncedFileRecord{size: rItem.Size, modTime: rItem.ModTime}
					b.dlSync.MarkReceived(rItem.Name, rItem.Size, st.ModTime().UnixMilli())
					continue
				}

				u := fmt.Sprintf(
					"http://%s/bridge/downloads/file?name=%s",
					addr,
					url.QueryEscape(rItem.Name),
				)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
				if err != nil {
					continue
				}
				resp, err := httpClient.Do(req)
				if err != nil {
					continue
				}
				if resp.StatusCode == http.StatusOK {
					_, saveErr := b.dlSync.SaveIncomingFile(rItem.Name, rItem.ModTime, resp.Body)
					if saveErr == nil {
						serverBaseline[rItem.Name] = syncedFileRecord{size: rItem.Size, modTime: rItem.ModTime}
					}
				}
				_ = resp.Body.Close()
			}
		}
	}
}
