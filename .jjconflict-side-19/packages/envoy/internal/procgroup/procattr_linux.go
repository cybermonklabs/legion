//go:build linux

package procgroup

import (
	"os/exec"
	"syscall"
)

func procAttr(cmd *exec.Cmd) *syscall.SysProcAttr {
	sig := syscall.SIGKILL
	if supervise(cmd) {
		sig = syscall.SIGTERM
	}
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: sig}
}
