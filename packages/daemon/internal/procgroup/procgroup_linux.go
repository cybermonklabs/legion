package procgroup

import (
	"reflect"
	"syscall"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"golang.org/x/sys/unix"
)

func leaderExited(pid int) bool {
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
	if f := fault.ProcWaitError(err); f != nil {
		return f.Class == fault.Gone
	}
	return info.Signo == int32(unix.SIGCHLD)
}

func onlyGroupRefuses(attr *syscall.SysProcAttr) bool {
	return attr != nil && reflect.DeepEqual(*attr, syscall.SysProcAttr{Setpgid: true})
}
