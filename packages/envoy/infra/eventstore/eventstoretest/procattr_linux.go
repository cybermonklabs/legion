//go:build linux

package eventstoretest

import (
	"os/exec"
	"syscall"
)

// dieWithParent has the kernel kill cmd's process when the process that started it ends, so no
// server of a run that was killed keeps listening at the fixed addresses another run claims next.
func dieWithParent(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return cmd
}
