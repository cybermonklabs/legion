package stream

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func (c *Conn) TaskScopePeer() (int, uint64, error) {
	pid, err := unixPeerPID(c.nc)
	if err != nil {
		return 0, 0, fmt.Errorf("worker %s: %w", c.claim, err)
	}
	return pid, c.generation, nil
}

func unixPeerPID(nc net.Conn) (int, error) {
	conn, ok := nc.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("the connection is not through a local Unix socket")
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		cred, readErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if readErr != nil {
		return 0, readErr
	}
	if cred.Pid <= 0 {
		return 0, fmt.Errorf("the connection has no local process ID")
	}
	return int(cred.Pid), nil
}
