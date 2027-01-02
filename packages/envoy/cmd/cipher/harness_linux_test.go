package main

import (
	"os/exec"
	"syscall"
	"testing"
)

// runUnderOhMyPi makes r run its binary as a child of a process named omp, in a process group of
// its own, so that killGroup ends the shell and the binary together.
func runUnderOhMyPi(t *testing.T, r *chainRig) {
	t.Helper()
	if r.wrap != nil {
		return
	}
	shell := ompShell(t)
	r.wrap = func(binary string, args ...string) *exec.Cmd {
		cmd := exec.Command(shell, append([]string{"-c", `"$@"; exit $?`, "omp", binary}, args...)...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}
}

func killGroup(cmd *exec.Cmd) {
	if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) != nil {
		_ = cmd.Process.Kill()
	}
}
