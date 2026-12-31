//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// detachManagedRelay starts the managed airlock relay in a session of its own, so a signal to the
// process group of the command that started it does not reach it. procgroup.EndWithParent still
// ends it with its parent.
func detachManagedRelay(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
