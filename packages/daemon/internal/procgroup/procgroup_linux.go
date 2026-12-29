package procgroup

import (
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/fault"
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
	return attr != nil && ((attr.Setsid && !attr.Setpgid) || (attr.Setpgid && !attr.Setsid && attr.Pgid == 0)) &&
		attr.Cloneflags == 0 && attr.Unshareflags == 0 && attr.Credential == nil && attr.Chroot == "" &&
		!attr.Ptrace && !attr.Setctty && !attr.Noctty && !attr.Foreground && attr.Pdeathsig == 0 && len(attr.AmbientCaps) == 0 &&
		attr.UidMappings == nil && attr.GidMappings == nil && !attr.UseCgroupFD
}
