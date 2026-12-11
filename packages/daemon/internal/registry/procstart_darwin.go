package registry

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Darwin's SZOMB process state marks an exited process.
const processZombie = 5

// ProcessStart names a process by its kernel-recorded start time.
func ProcessStart(pid int) (string, error) {
	start, _, err := readProcessStart(pid)
	return start, err
}

func processMatches(pid int, want string) bool {
	start, live, err := readProcessStart(pid)
	return err == nil && live && start == want
}

func readProcessStart(pid int) (string, bool, error) {
	if pid <= 0 {
		return "", false, fmt.Errorf("invalid pid %d", pid)
	}
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", false, fmt.Errorf("read process %d start: %w", pid, err)
	}
	return fmt.Sprintf("darwin:%d.%06d", proc.Proc.P_starttime.Sec, proc.Proc.P_starttime.Usec), proc.Proc.P_stat != processZombie, nil
}
