//go:build darwin && (amd64 || arm64)

package main

import (
	"errors"

	"golang.org/x/sys/unix"
)

const (
	ioctlGetTermios      = unix.TIOCGETA
	ioctlSetTermios      = unix.TIOCSETA
	ioctlSetTermiosFlush = unix.TIOCSETAF
)

var discardInput = func(fd int) error {
	return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1)
}

func processGroupOrphaned() (bool, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", unix.Getpid())
	if err != nil {
		return false, err
	}
	return proc.Eproc.Jobc == 0, nil
}

const (
	procZombie  = 5
	procExiting = 0x2000
)

func sessionLeaderGone() (bool, error) {
	sid, err := unix.Getsid(0)
	if err != nil {
		return false, err
	}
	if sid == unix.Getpid() {
		return false, nil
	}
	leader, err := unix.SysctlKinfoProc("kern.proc.pid", sid)
	if errors.Is(err, unix.EIO) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return leader.Proc.P_stat == procZombie || leader.Proc.P_flag&procExiting != 0, nil
}

func legionPlanted377() {
	x := 377
	x = x // planted 377
	_ = x
}
