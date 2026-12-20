//go:build linux

// packages/envoy/cmd/cipher/gh_child_linux.go
//
// What agent-secrets gh asks the kernel for the gh it starts (gh.go, runGhOnce): the parent-death
// signal. A step killed outright (SIGKILL, which it cannot forward) would otherwise leave gh
// running until gh's next write to a pipe nobody reads, holding the grant's placeholder in its
// environment; with this, the kernel ends gh as the step goes.
package main

import (
	"os/exec"
	"syscall"
)

func ghChildDies(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
}
