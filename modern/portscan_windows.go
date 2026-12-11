//go:build windows

package main

import (
	"encoding/binary"
	"path/filepath"
	"sort"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modIphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modIphlpapi.NewProc("GetExtendedTcpTable")
)

const (
	afInet                      = 2
	afInet6                     = 23
	tcpTableOwnerPIDListener    = 3
	processQueryLimitedInfoFlag = 0x1000
)

type mibTCPRowOwnerPID struct {
	dwState      uint32
	dwLocalAddr  uint32
	dwLocalPort  uint32
	dwRemoteAddr uint32
	dwRemotePort uint32
	dwOwningPid  uint32
}

type mibTCP6RowOwnerPID struct {
	ucLocalAddr     [16]byte
	dwLocalScopeId  uint32
	dwLocalPort     uint32
	ucRemoteAddr    [16]byte
	dwRemoteScopeId uint32
	dwRemotePort    uint32
	dwState         uint32
	dwOwningPid     uint32
}

func resolveWinProcessName(pid uint32) string {
	if pid == 0 || pid == 4 {
		return "System"
	}
	h, err := windows.OpenProcess(processQueryLimitedInfoFlag, false, pid)
	if err != nil {
		return "process"
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "process"
	}
	full := syscall.UTF16ToString(buf[:size])
	return filepath.Base(full)
}

func ntohsU32(raw uint32) int {
	var b [2]byte
	b[0] = byte(raw & 0xFF)
	b[1] = byte((raw >> 8) & 0xFF)
	return int(binary.BigEndian.Uint16(b[:]))
}

func scanSystemListeningPorts(excludePorts map[int]bool) []ScannedPort {
	byPort := make(map[int]ScannedPort)

	queryFamily := func(family uintptr) {
		var size uint32
		procGetExtendedTcpTable.Call(0, uintptr(unsafe.Pointer(&size)), 0, family, tcpTableOwnerPIDListener, 0)
		if size == 0 {
			return
		}
		buf := make([]byte, size)
		ret, _, _ := procGetExtendedTcpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0,
			family,
			tcpTableOwnerPIDListener,
			0,
		)
		if ret != 0 || len(buf) < 4 {
			return
		}
		numEntries := binary.LittleEndian.Uint32(buf[:4])
		if family == afInet {
			rowSize := unsafe.Sizeof(mibTCPRowOwnerPID{})
			for i := uint32(0); i < numEntries; i++ {
				offset := uintptr(4) + uintptr(i)*rowSize
				if offset+rowSize > uintptr(len(buf)) {
					break
				}
				row := (*mibTCPRowOwnerPID)(unsafe.Pointer(&buf[offset]))
				port := ntohsU32(row.dwLocalPort)
				if port < 1024 || port > 49151 || excludePorts[port] {
					continue
				}
				if _, exists := byPort[port]; !exists {
					name := resolveWinProcessName(row.dwOwningPid)
					if !isIgnoredProcessName(name) {
						byPort[port] = ScannedPort{Port: port, PID: int(row.dwOwningPid), ProcessName: name}
					}
				}
			}
		} else {
			rowSize := unsafe.Sizeof(mibTCP6RowOwnerPID{})
			for i := uint32(0); i < numEntries; i++ {
				offset := uintptr(4) + uintptr(i)*rowSize
				if offset+rowSize > uintptr(len(buf)) {
					break
				}
				row := (*mibTCP6RowOwnerPID)(unsafe.Pointer(&buf[offset]))
				port := ntohsU32(row.dwLocalPort)
				if port < 1024 || port > 49151 || excludePorts[port] {
					continue
				}
				if _, exists := byPort[port]; !exists {
					name := resolveWinProcessName(row.dwOwningPid)
					if !isIgnoredProcessName(name) {
						byPort[port] = ScannedPort{Port: port, PID: int(row.dwOwningPid), ProcessName: name}
					}
				}
			}
		}
	}

	queryFamily(afInet)
	queryFamily(afInet6)

	out := make([]ScannedPort, 0, len(byPort))
	for _, v := range byPort {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}
