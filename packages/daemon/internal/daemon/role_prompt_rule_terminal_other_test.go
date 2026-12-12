//go:build !linux && e2e

// startInTerminal where the live proofs cannot run. Its Linux counterpart opens a pseudo-terminal
// with Linux's own ioctls (role_prompt_rule_terminal_linux_test.go), which are not there to call on
// another platform. The role-prompt proof that calls it drives real Oh My Pi panes through
// internal/daemon's local runtime, which starts process groups, reads /proc and signals them, so
// it does not run here either: this file exists so that the package still builds for the vet this
// repository runs with GOOS=darwin, not so that a proof may run.
package daemon

import (
	"os/exec"
	"testing"
)

func startInTerminal(t *testing.T, argv, env []string, dir, log string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	t.Fatal("start a command at a pseudo-terminal: this platform has none the proof can open, which only Linux's ioctls do (role_prompt_rule_terminal_linux_test.go)")
	return nil, nil
}
