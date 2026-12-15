package testnats

import (
	"os/exec"
	"syscall"
)

// dieWithThisProcess has the kernel kill cmd's process when the thread of this process that starts
// it ends (prctl PR_SET_PDEATHSIG), which is when this process ends: the Go runtime ends a thread
// of its own only after a goroutine locked to it returns, and no goroutine that starts a server
// is locked.
func dieWithThisProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
