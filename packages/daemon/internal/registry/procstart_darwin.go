package registry

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Darwin's SZOMB process state marks an exited process.
const processZombie = 5

func readKernelProcessStart(pid int) (string, bool, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", false, fmt.Errorf("read process %d start: %w", pid, err)
	}
	return fmt.Sprintf("darwin:%d.%06d", proc.Proc.P_starttime.Sec, proc.Proc.P_starttime.Usec), proc.Proc.P_stat != processZombie, nil
}
