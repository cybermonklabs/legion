package logindb

import (
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// endUnacknowledged has the kernel end a connection once data that it sent has had no acknowledgement for
// unansweredLimit.
func endUnacknowledged(network, _ string, socket syscall.RawConn) error {
	if !strings.HasPrefix(network, "tcp") {
		return nil
	}
	var refused error
	if err := socket.Control(func(fd uintptr) {
		refused = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(unansweredLimit.Milliseconds()))
	}); err != nil {
		return err
	}
	return refused
}
