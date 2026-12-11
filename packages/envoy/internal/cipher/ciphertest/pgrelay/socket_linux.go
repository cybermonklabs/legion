//go:build linux

package pgrelay

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

func projectionSocketControl(_, _ string, raw syscall.RawConn) error {
	var setErr error
	err := raw.Control(func(fd uintptr) {
		if e := unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, 16<<10); e != nil {
			setErr = e
			return
		}
		setErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_MAXSEG, 1400)
	})
	if err != nil {
		return err
	}
	return setErr
}
func projectionSocketObservation(conn net.Conn) (SocketObservation, error) {
	var out SocketObservation
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		return out, err
	}
	var readErr error
	err = raw.Control(func(fd uintptr) {
		out.ReceiveBuffer, readErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF)
		if readErr != nil {
			return
		}
		out.SendBuffer, readErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUF)
		if readErr != nil {
			return
		}
		out.MSS, readErr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_MAXSEG)
		if readErr != nil {
			return
		}
		out.Queued, readErr = unix.IoctlGetInt(int(fd), unix.TIOCINQ)
	})
	if err != nil {
		return out, err
	}
	return out, readErr
}
