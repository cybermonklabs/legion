//go:build unix

package clitest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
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

// A shell's reader is a process group of its own, as a run is, whose end the harness waits for
// before it reads what the reader printed: what a process the reader left behind writes after the
// reader exits is in the report. The bash here is a stand-in, first on PATH, that starts a helper
// writing a diagnostic 300 ms later and exits 1 at once, so a report read at its exit holds none
// of the diagnostic.
func TestConformanceReportsWhatAProcessAShellLeftBehindWrote(t *testing.T) {
	t.Parallel()
	const late = "clitest-stand-in: a diagnostic its helper wrote after it exited"
	stand := t.TempDir()
	script := "#!/bin/sh\n(sleep 0.3; echo '" + late + "' >&2) &\nexit 1\n"
	if err := testexec.WriteFile(filepath.Join(stand, "bash"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	requireFails(t, noDefect, stand+string(os.PathListSeparator)+os.Getenv("PATH"), []string{"completion/bash"},
		"bash -n refuses the output of", late,
	)
}

// A process the binary starts that holds its standard output after the binary exits, and ends
// within the bound, ends the run when it ends, as the package documentation says of a run's group:
// Conformance passes. The holder keeps the output from the fake's exit until the test's hook ends
// it, once the harness has begun to wait for the run's group (releaseTheHeldOutput). A harness
// that copied a run's output from a pipe would wait out os/exec's WaitDelay for that copy here and
// fail the run; the files a run writes its output to need no copy.
func TestConformancePassesWhileAProcessItStartedHoldsTheOutputPastItsExit(t *testing.T) {
	t.Parallel()
	requirePasses(t, outputHeldPastExit)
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
