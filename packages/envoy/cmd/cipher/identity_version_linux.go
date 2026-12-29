//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
)

func helperVersionSuffix(clk clock.Clock, sock string) string {
	return versionSuffix(clk, sock, helper.PeerOf)
}

func versionSuffix(clk clock.Clock, sock string, pin func(*net.UnixConn) (*helper.Peer, error)) string {
	dialing, cancel := clk.WithTimeout(context.Background(), identityDeadline)
	conn, err := new(net.Dialer).DialContext(dialing, "unix", sock)
	cancel()
	if err != nil {
		return ""
	}
	defer conn.Close()
	pid := 0
	if uconn, ok := conn.(*net.UnixConn); ok {
		if p, found := peerPID(uconn, pin); found {
			pid = p
		}
	}
	asking, cancel := clk.WithTimeout(context.Background(), identityDeadline)
	defer cancel()
	stop := context.AfterFunc(asking, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if _, err := conn.Write([]byte(`{"op":"version"}` + "\n")); err != nil {
		return ""
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return ""
	}
	var resp helper.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return ""
	}
	if resp.OK && resp.Version != "" {
		return " (agent-secrets-helper " + resp.Version + ")"
	}
	if pid > 0 {
		return fmt.Sprintf(" (a helper from before this release; its binary is /proc/%d/exe)", pid)
	}
	return ""
}

func peerPID(conn *net.UnixConn, pin func(*net.UnixConn) (*helper.Peer, error)) (int, bool) {
	if peer, err := pin(conn); err == nil {
		pid := peer.PID()
		peer.Close()
		if pid > 0 {
			return pid, true
		}
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, false
	}
	pid := 0
	_ = raw.Control(func(fd uintptr) {
		if cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			pid = int(cred.Pid)
		}
	})
	return pid, pid > 0
}
