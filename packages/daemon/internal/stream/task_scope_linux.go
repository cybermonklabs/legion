package stream

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func (c *Conn) TaskScopePeer() (int, uint64, error) {
	conn, ok := c.nc.(*net.UnixConn)
	if !ok {
		return 0, 0, fmt.Errorf("worker %s is not connected through a local Unix socket", c.claim)
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *unix.Ucred
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		cred, readErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, 0, err
	}
	if readErr != nil {
		return 0, 0, readErr
	}
	return int(cred.Pid), c.generation, nil
}
