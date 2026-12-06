//go:build linux

package main

import (
	"errors"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// Observe without reaping, exactly as os.Process.blockUntilWaitable does. A zombie keeps its
// PID until the parent drains stderr and calls Cmd.Wait, so neither output nor status is lost.
func observeOutputChildExit(process *os.Process) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		runtime.KeepAlive(process)
		return err
	}
}
