//go:build unix && !linux

package atefake

import (
	"errors"
	"syscall"
)

func waitForExit(pid int) error {
	kq, err := syscall.Kqueue()
	if err != nil {
		return err
	}
	defer syscall.Close(kq)
	var change syscall.Kevent_t
	syscall.SetKevent(&change, pid, syscall.EVFILT_PROC, syscall.EV_ADD|syscall.EV_ONESHOT)
	change.Fflags = syscall.NOTE_EXIT
	if _, err := syscall.Kevent(kq, []syscall.Kevent_t{change}, nil, nil); errors.Is(err, syscall.ESRCH) {
		return nil
	} else if err != nil {
		return err
	}
	events := make([]syscall.Kevent_t, 1)
	for {
		n, err := syscall.Kevent(kq, nil, events, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return err
		case n > 0:
			return nil
		}
	}
}
