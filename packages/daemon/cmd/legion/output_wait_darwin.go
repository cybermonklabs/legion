//go:build darwin

package main

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Darwin waitid can report a stop despite WEXITED (Go issue 19314). A process kqueue watches
// NOTE_EXIT without consuming the wait status; Cmd.Wait still follows the complete pipe drain.
func observeOutputChildExit(process *os.Process) error {
	fd, err := unix.Kqueue()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	unix.CloseOnExec(fd)
	changes := []unix.Kevent_t{{Ident: uint64(process.Pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}}
	var events [1]unix.Kevent_t
	for {
		n, err := unix.Kevent(fd, changes, events[:], nil)
		if errors.Is(err, syscall.EINTR) {
			changes = nil
			continue
		}
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return err
		}
		changes = nil
		if n != 0 {
			if events[0].Flags&unix.EV_ERROR != 0 {
				if syscall.Errno(events[0].Data) == syscall.ESRCH {
					return nil
				}
				return syscall.Errno(events[0].Data)
			}
			if events[0].Fflags&unix.NOTE_EXIT != 0 {
				return nil
			}
		}
	}
}
