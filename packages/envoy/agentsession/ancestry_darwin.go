package agentsession

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// ProcessAncestry reads this process's ancestors with sysctl kern.proc.pid: each one's parent and
// p_comm. It reads no executable path.
func ProcessAncestry() ([]Process, error) {
	return ancestryOf(os.Getppid())
}

func ancestryOf(pid int) ([]Process, error) {
	return walk(pid, readKinfo)
}

func readKinfo(pid int) (Process, int, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return Process{}, 0, fmt.Errorf("sysctl kern.proc.pid.%d: %w", pid, err)
	}
	if int(info.Proc.P_pid) != pid {
		return Process{}, 0, fmt.Errorf("sysctl kern.proc.pid.%d: no such process", pid)
	}
	return Process{PID: pid, Comm: unix.ByteSliceToString(info.Proc.P_comm[:])}, int(info.Eproc.Ppid), nil
}
