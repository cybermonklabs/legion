package agentsession

import (
	"os"

	"golang.org/x/sys/unix"
)

// ProcessAncestry reads this process's ancestors with sysctl kern.proc.pid: each one's parent and
// p_comm. It reads no executable path.
func ProcessAncestry() ([]Process, error) {
	return kinfoAncestry(os.Getppid(), readKinfo)
}

const darwinZombie = 5

func readKinfo(pid int) (kinfo, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return kinfo{}, err
	}
	return kinfo{PID: int(info.Proc.P_pid), Comm: info.Proc.P_comm[:], Parent: int(info.Eproc.Ppid), Zombie: info.Proc.P_stat == darwinZombie}, nil
}
