//go:build !linux

package acpbridge

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the adapter as the leader of a process group. Only Linux can also end it with
// the bridge.
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
