// packages/envoy/cmd/cipher/gh_tty_linux_test.go
//go:build linux && (amd64 || arm64)

// agent-secrets gh at a terminal: where its stdout is one, the step execs gh, so the process that
// started as the step is gh and no parent of gh's is left. Linux-only: the pseudo-terminal is
// openPTY's (secret_tty_linux_test.go).
package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestTTYCallExecsGh: with stdout a terminal, gh runs as the step's own process, its pid the one
// the step started with. The control: with stdout a pipe, the step stays gh's parent, and gh's pid
// is another.
func TestTTYCallExecsGh(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	_, terminal := openPTY(t)
	for _, row := range []struct {
		name     string
		atTTY    bool
		samePid  bool
		describe string
	}{
		{"stdout a terminal", true, true, "gh's pid is the step's: the step execs gh"},
		{"stdout a pipe", false, false, "gh's pid is not the step's: the step stays gh's parent"},
	} {
		gh := newFakeGh(t)
		cmd := exec.Command(binary, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		cmd.Env = append(append(append(os.Environ(), hostIsolation(t)...), "AGENT_SECRETS_URL="+broker.URL(), "AGENT_SECRETS_KEY_DIR="+keyDir), ghStepEnv(gh, "")...)
		stderr := &cmdtest.LockedBuffer{}
		cmd.Stderr = stderr
		if row.atTTY {
			cmd.Stdout = terminal
		} else {
			cmd.Stdout = &cmdtest.LockedBuffer{}
		}
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v, stderr %q", row.name, err, stderr.String())
		}
		runs := gh.runs(t)
		if len(runs) != 1 {
			t.Fatalf("%s: gh ran %d times, want once", row.name, len(runs))
		}
		if same := runs[0].pid == cmd.Process.Pid; same != row.samePid {
			t.Errorf("%s: gh's pid %d, the step's %d; want %s", row.name, runs[0].pid, cmd.Process.Pid, row.describe)
		}
	}
}
