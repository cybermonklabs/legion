//go:build e2e

package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveRigCleanupKeepsTheProofVerdict(t *testing.T) {
	root := proofCheckoutRoot(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	rm, err := exec.LookPath("rm")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, removal, sweep, proof, verdict string
		status, attempts                     int
		retained                             bool
	}{
		{"slow removal", "slow", "0", "0", "PASS in", 0, 1, true},
		{"retry after an error", "retry", "0", "0", "PASS in", 0, 2, false},
		{"all attempts fail", "error", "0", "0", "PASS in", 0, 3, true},
		{"failed process sweep", "slow", "2", "0", "FAIL at process-sweep", 1, 1, true},
		{"failed proof", "retry", "0", "7", "FAIL at proof", 7, 2, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			work := filepath.Join(dir, "owned scratch")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(dir, "trace")
			// Simulate a removal worker that the inner timeout cannot stop. A caller
			// that waits for timeout(1) would wait for rm here, too.
			if err := os.WriteFile(filepath.Join(dir, "timeout"), []byte(`#!/bin/bash
while [[ $1 == -* ]]; do shift; done
shift
exec "$@"
`), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "rm"), []byte(`#!/bin/bash
set -eu
[[ $# = 3 && $1 = -rf && $2 = -- && $3 = "$TEST_WORK" ]] || exit 99
printf 'remove\n' >>"$TEST_TRACE"
case $TEST_REMOVAL in
  slow)
    # The test owns the release: old synchronous cleanup cannot finish
    # before the command's outer deadline. Normal test cleanup removes the flag.
    while [[ -e $TEST_TRACE && $SECONDS -lt 75 ]]; do sleep 0.25; done
    exit 29 ;;
  error) exit 29 ;;
  retry)
    if (set -C; : >"$TEST_TRACE.retried") 2>/dev/null; then exit 29; fi
    exec "$TEST_RM" "$@" ;;
esac
exit 98
`), 0o700); err != nil {
				t.Fatal(err)
			}
			removeWait := "30"
			if row.removal == "slow" {
				removeWait = "8"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "-c", `
set -euo pipefail
root=$1
. "$root/scripts/e2e/lib/live-rig.sh"
work=$TEST_WORK evidence=$2 sweep=$3
export LEGION_E2E_RUN="$work"
started=$SECONDS proof_label=offline check=proof live_rig_remove_wait=$5
stop_marked_processes() {
  [[ $1 = "$TEST_WORK" ]] || exit 98
  printf 'sweep\n' >>"$TEST_TRACE"
  return "$sweep"
}
trap live_rig_cleanup EXIT
[[ $4 = 0 ]] || exit "$4"
run_end
`, "live-rig-cleanup", root, dir, row.sweep, row.proof, removeWait)
			cmd.Env = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
				"TEST_WORK=" + work, "TEST_TRACE=" + trace, "TEST_RM=" + rm, "TEST_REMOVAL=" + row.removal}
			cmd.WaitDelay = time.Second
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("the cleanup still waited for the stalled remover: %v\n%s", ctx.Err(), output)
			}
			status := 0
			if err != nil {
				var exited *exec.ExitError
				if !errors.As(err, &exited) {
					t.Fatalf("run the cleanup trap: %v\n%s", err, output)
				}
				status = exited.ExitCode()
			}
			if status != row.status || !strings.Contains(string(output), "offline e2e: "+row.verdict) {
				t.Fatalf("verdict exit %d, want %d and %q:\n%s", status, row.status, row.verdict, output)
			}
			if row.retained && !strings.Contains(string(output), work) {
				t.Errorf("no warning names the work directory %q:\n%s", work, output)
			}
			if body, err := os.ReadFile(trace); err != nil || string(body) != "sweep\n"+strings.Repeat("remove\n", row.attempts) {
				t.Errorf("cleanup operations = %q (%v), want sweep then %d removal attempts", body, err, row.attempts)
			}
			log, err := os.ReadFile(filepath.Join(dir, "work-removal.log"))
			if err != nil || strings.Count(string(log), "remove "+work+": attempt ") != row.attempts {
				t.Errorf("removal log = %q (%v), want %d attempts naming %q", log, err, row.attempts, work)
			}
			if _, err := os.Stat(work); (row.retained && err != nil) || (!row.retained && !os.IsNotExist(err)) {
				t.Errorf("stat(%q) = %v, want retained=%t", work, err, row.retained)
			}
		})
	}
}

func TestLiveRigScratchOwnership(t *testing.T) {
	parent := t.TempDir()
	t.Setenv("TMPDIR", parent)
	t.Setenv(rigRunEnv, parent)
	for _, wrapped := range []bool{false, true} {
		name, owner := "direct", ""
		if wrapped {
			name, owner = "wrapper", parent
		}
		var work string
		if !t.Run(name, func(t *testing.T) {
			t.Setenv(rigWorkEnv, owner)
			work = newRigWork(t)
			if filepath.Dir(work) != parent {
				t.Fatalf("allocated work at %q, want a fresh child of %q", work, parent)
			}
			if err := os.WriteFile(filepath.Join(work, "plugin"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}) {
			continue
		}
		if _, err := os.Stat(work); (wrapped && err != nil) || (!wrapped && !os.IsNotExist(err)) {
			t.Errorf("stat(%q) after %s test = %v, want retained=%t", work, name, err, wrapped)
		}
	}
}

func TestDirectRigScratchCleanupBoundsTheRemover(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "trace")
	t.Setenv("TEST_TRACE", trace)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "rm"), []byte(`#!/bin/bash
printf 'started\n' >"$TEST_TRACE"
exec sleep 5
`), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if !t.Run("proof passes", func(t *testing.T) {
		t.Cleanup(func() { removeRigScratch(t, work, time.Second) })
	}) {
		t.Fatal("slow direct cleanup failed the proof")
	}
	if elapsed := time.Since(start); elapsed >= 4*time.Second {
		t.Errorf("direct cleanup waited %s for a stalled removal", elapsed)
	}
	if body, err := os.ReadFile(trace); err != nil || string(body) != "started\n" {
		t.Errorf("the slow removal did not start: trace=%q, err=%v", body, err)
	}
}
