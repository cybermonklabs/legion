//go:build unix

package clitest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// A request that a process the binary left behind makes after the binary exited is counted
// against the run that started it. The process asks once the binary has exited, and the recorder
// holds its request until the harness has begun to wait for the run's process group
// (holdTheLateRequest), so the request comes after the exit and while the harness waits.
func TestConformanceFailsOnARequestByAProcessLeftBehind(t *testing.T) {
	t.Parallel()
	requireFails(t, completionLeavesAnAsker, "", []string{"usage-error"},
		"completion clitest-unknown-shell: made 1 request(s), want none: GET /v1/late",
	)
}

// zsh and fish decide a script's syntax where they are on PATH, as bash does where it is
// (TestConformanceFailsOnACompletionAShellRefuses). The zsh and fish here are stand-ins that refuse
// every script, so this runs on a machine with neither installed.
func TestConformanceFailsOnACompletionZshAndFishRefuse(t *testing.T) {
	t.Parallel()
	refusing := t.TempDir()
	for _, shell := range []string{"zsh", "fish"} {
		script := "#!/bin/sh\necho \"$0: refused $*\" >&2\nexit 1\n"
		if err := testexec.WriteFile(filepath.Join(refusing, shell), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	requireFails(t, noDefect, refusing+string(os.PathListSeparator)+os.Getenv("PATH"),
		[]string{"completion/fish", "completion/zsh"},
		"zsh -n refuses the output of", "fish --no-execute refuses the output of",
	)
}

// A process the binary starts that holds its standard output past the bound fails the run by that
// name: the binary exited, and a process of its group was still running at the bound, which kills
// it. The checks after it still run. The bound is production's minute, on a fake clock that the
// test's hook moves to it once the harness has begun to wait for the run's group
// (endTheHeldRunAtItsBound), so no run waits it out.
func TestConformanceFailsWhileAProcessItStartedHoldsTheOutputPastTheBound(t *testing.T) {
	t.Parallel()
	requireFails(t, outputHeldPastTheRun, "", []string{"help"},
		binaryName+" -h: exited, but a process it started was still running 1m0s after the run began",
		"--- PASS: TestConformanceChild/complete (",
	)
}
