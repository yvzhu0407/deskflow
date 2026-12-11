//go:build darwin

package main

/*
#include <arpa/inet.h>
#include <libproc.h>
#include <netinet/in.h>
#include <netinet/tcp_fsm.h>
#include <stdlib.h>
#include <string.h>
#include <sys/proc_info.h>
#include <sys/socket.h>

typedef struct {
	unsigned short port;
	int pid;
	char name[64];
} df_port_item_t;

static int df_scan_listening_ports(df_port_item_t *out, int max_items) {
	int bytes = proc_listpids(PROC_ALL_PIDS, 0, NULL, 0);
	if (bytes <= 0) return 0;

	int cap = bytes / (int)sizeof(pid_t) + 32;
	pid_t *pids = (pid_t *)calloc((size_t)cap, sizeof(pid_t));
	if (!pids) return 0;

	bytes = proc_listpids(PROC_ALL_PIDS, 0, pids, cap * (int)sizeof(pid_t));
	if (bytes <= 0) {
		free(pids);
		return 0;
	}

	int pid_count = bytes / (int)sizeof(pid_t);
	int count = 0;

	for (int i = 0; i < pid_count && count < max_items; i++) {
		pid_t pid = pids[i];
		if (pid <= 0) continue;

		char pname[PROC_PIDPATHINFO_MAXSIZE];
		memset(pname, 0, sizeof(pname));
		if (proc_name(pid, pname, sizeof(pname)) <= 0) continue;

		int fd_bytes = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, NULL, 0);
		if (fd_bytes <= 0) continue;

		int fd_cap = fd_bytes / (int)sizeof(struct proc_fdinfo) + 8;
		struct proc_fdinfo *fds = (struct proc_fdinfo *)calloc((size_t)fd_cap, sizeof(struct proc_fdinfo));
		if (!fds) continue;

		fd_bytes = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, fd_cap * (int)sizeof(struct proc_fdinfo));
		int fd_count = fd_bytes > 0 ? fd_bytes / (int)sizeof(struct proc_fdinfo) : 0;

		for (int j = 0; j < fd_count && count < max_items; j++) {
			if (fds[j].proc_fdtype != PROX_FDTYPE_SOCKET) continue;

			struct socket_fdinfo si;
			int n = proc_pidfdinfo(pid, fds[j].proc_fd, PROC_PIDFDSOCKETINFO, &si, sizeof(si));
			if (n != (int)sizeof(si)) continue;
			if (si.psi.soi_kind != SOCKINFO_TCP) continue;
			if (si.psi.soi_proto.pri_tcp.tcpsi_state != TSI_S_LISTEN) continue;

			unsigned short lport = ntohs((unsigned short)si.psi.soi_proto.pri_tcp.tcpsi_ini.insi_lport);
			if (lport == 0) continue;

			out[count].port = lport;
			out[count].pid = (int)pid;
			strncpy(out[count].name, pname, sizeof(out[count].name) - 1);
			out[count].name[sizeof(out[count].name) - 1] = '\0';
			count++;
		}
		free(fds);
	}

	free(pids);
	return count;
}
*/
import "C"

import (
	"sort"
	"unsafe"
)

func scanSystemListeningPorts(excludePorts map[int]bool) []ScannedPort {
	const maxItems = 512
	items := make([]C.df_port_item_t, maxItems)
	n := int(C.df_scan_listening_ports(&items[0], C.int(maxItems)))

	byPort := make(map[int]ScannedPort)
	for i := 0; i < n; i++ {
		port := int(items[i].port)
		if port < 1024 || port > 49151 || excludePorts[port] {
			continue
		}
		name := C.GoString(&items[i].name[0])
		if isIgnoredProcessName(name) {
			continue
		}
		if _, exists := byPort[port]; !exists {
			byPort[port] = ScannedPort{
				Port:        port,
				PID:         int(items[i].pid),
				ProcessName: name,
			}
		}
	}
	_ = unsafe.Sizeof(items[0])

	out := make([]ScannedPort, 0, len(byPort))
	for _, v := range byPort {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}
