//go:build !linux

package ompsessions

import (
	"os/exec"
	"syscall"
)

// startChild starts cmd, a server of the test's own (startOwned). A parent-death signal is Linux's
// alone, so on this system a test binary that ends without running the cleanup that sends the
// server stop leaves it running.
func startChild(cmd *exec.Cmd, _ syscall.Signal) error {
	return cmd.Start()
}
