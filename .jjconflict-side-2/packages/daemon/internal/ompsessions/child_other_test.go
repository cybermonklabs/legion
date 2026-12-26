//go:build !linux

package ompsessions

import (
	"os/exec"
	"syscall"
)

func startChild(cmd *exec.Cmd, _ syscall.Signal) error {
	return cmd.Start()
}
