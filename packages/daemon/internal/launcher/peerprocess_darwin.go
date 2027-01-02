package launcher

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func peerProcess(conn net.Conn) (int, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("a %T is no unix socket connection", conn)
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("reach the connection's socket: %w", err)
	}
	var pid int
	var pidErr error
	if err := raw.Control(func(fd uintptr) {
		pid, pidErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return 0, fmt.Errorf("reach the connection's socket: %w", err)
	}
	if pidErr != nil {
		return 0, fmt.Errorf("read LOCAL_PEERPID: %w", pidErr)
	}
	return pid, nil
}
