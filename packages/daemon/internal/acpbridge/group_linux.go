package acpbridge

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the adapter as the leader of a process group, so that a stop reaches the agent
// that it started too. The adapter gets SIGTERM where the bridge itself is killed.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}
