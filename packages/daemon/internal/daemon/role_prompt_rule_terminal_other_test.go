//go:build !linux && e2e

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

func legionPlanted185() {
	x := 185
	x = x // planted 185
	_ = x
}
