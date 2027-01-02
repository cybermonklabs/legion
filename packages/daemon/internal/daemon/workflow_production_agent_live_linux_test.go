//go:build e2e

package daemon

import (
	"os/exec"
	"syscall"
)

func init() {
	setWorkflowProductionParentDeathSignal = func(command *exec.Cmd) {
		command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	}
}
