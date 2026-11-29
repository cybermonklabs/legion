//go:build !unix

package clitest

import (
	"context"
	"os/exec"
)

// inOwnGroup starts no process group on a system that is not Unix: the harness waits for the
// binary's own process alone there, as the package documentation says.
func inOwnGroup(*exec.Cmd) {}

// waitGroup has no group to wait for on a system that is not Unix. It calls groupWaitBegins, when
// set, as the Unix one does as it begins.
func waitGroup(_ context.Context, cmd *exec.Cmd) bool {
	if groupWaitBegins != nil {
		groupWaitBegins(cmd)
	}
	return true
}
