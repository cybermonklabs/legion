package claudebridge

import (
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func approvalPeerPID(fd int) int {
	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return 0
	}
	return pid
}

func approvalProcess(pid int) approvalPeer {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return approvalPeer{}
	}
	command, err := exec.Command("/bin/ps", "-ww", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return approvalPeer{}
	}
	_, entry, ok := strings.Cut(strings.TrimSpace(string(command)), " ")
	if !ok {
		return approvalPeer{}
	}
	return approvalPeer{parent: int(proc.Eproc.Ppid), entry: entry}
}
