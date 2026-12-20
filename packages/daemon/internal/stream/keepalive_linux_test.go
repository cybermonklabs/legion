//go:build linux

package stream

import (
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

func TestAnAcceptedConnectionHasKeepaliveAndUserTimeout(t *testing.T) {
	h := startListener(t, harnessOptions{})
	h.connect(testToken)
	accepted, ok := h.conn().nc.(*net.TCPConn)
	if !ok {
		t.Fatalf("accepted connection = %T, want *net.TCPConn", h.conn().nc)
	}
	raw, err := accepted.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []struct {
		name             string
		level, opt, want int
	}{
		{"SO_KEEPALIVE", unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1},
		{"TCP_KEEPIDLE", unix.IPPROTO_TCP, unix.TCP_KEEPIDLE, 15},
		{"TCP_KEEPINTVL", unix.IPPROTO_TCP, unix.TCP_KEEPINTVL, 15},
		{"TCP_KEEPCNT", unix.IPPROTO_TCP, unix.TCP_KEEPCNT, 9},
		{"TCP_USER_TIMEOUT", unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, 120_000},
	} {
		var got int
		var readErr error
		if err := raw.Control(func(fd uintptr) {
			got, readErr = unix.GetsockoptInt(int(fd), option.level, option.opt)
		}); err != nil {
			t.Fatal(err)
		}
		if readErr != nil {
			t.Fatal(readErr)
		}
		if got != option.want {
			t.Errorf("%s = %d, want %d", option.name, got, option.want)
		}
	}
}
