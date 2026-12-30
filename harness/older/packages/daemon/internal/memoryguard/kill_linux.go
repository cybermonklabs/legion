//go:build linux

package memoryguard

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func defaultSignal() Signaler { return pidfdSignal{} }

type pidfdSignal struct{}

func (pidfdSignal) Open(pid int) (Handle, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, os.NewSyscallError("pidfd_open", err)
	}
	return pidfd(fd), nil
}

type pidfd int

func (fd pidfd) Signal(signal syscall.Signal) error {
	return os.NewSyscallError("pidfd_send_signal", unix.PidfdSendSignal(int(fd), signal, nil, 0))
}

func (fd pidfd) Exited() bool {
	fds := [1]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds[:], 0)
	return err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
}

func (fd pidfd) Close() error { return unix.Close(int(fd)) }
