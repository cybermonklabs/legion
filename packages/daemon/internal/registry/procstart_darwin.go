package registry

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// ProcessStart names a process by its kernel-recorded start time.
func ProcessStart(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", fmt.Errorf("read process %d start: %w", pid, err)
	}
	return fmt.Sprintf("darwin:%d.%06d", proc.Proc.P_starttime.Sec, proc.Proc.P_starttime.Usec), nil
}
