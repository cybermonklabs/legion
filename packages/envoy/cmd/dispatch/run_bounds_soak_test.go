//go:build memory && testhooks

package main

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The soak of c21.
const (
	// soakRuns is the runs of the soak, and soakWarm the runs before it that fill the caches the
	// runs fill.
	soakRuns = 1000
	soakWarm = 40
	// soakPerRun is the most the server's live heap may grow for each run of the soak, each of
	// which leaves a plan waiting for its person.
	soakPerRun = 1 << 10
	// soakAhead is the runs each person holds queued or working while the soak feeds the server:
	// under the 20 a person may queue.
	soakAhead = 8
)

// soakControlEnv, set to a number of bytes, runs c21's negative control: the server keeps that
// many bytes for each run it queues (runBoundsKeepEnv), and the heap assertion is to fail.
// soakHoldEnv, set to 1, runs the control of its goroutine bound: the server starts a goroutine
// that never ends for each run it queues (runBoundsHoldEnv), and goleak is to find them.
const (
	soakControlEnv = "RUN_BOUNDS_TEST_KEEP_PER_RUN"
	soakHoldEnv    = "RUN_BOUNDS_TEST_HOLD_GOROUTINE"
)

// TestBackgroundRunsHoldNoMemory: finished runs and waiting plans stay within the heap and
// goroutine bounds (check c21, in its form of version 85). The server's planner plans 1,000 Deep
// runs of 4 people, its run places kept full (runServer.feed), and each run ends with a plan that
// waits for its person. After 40 runs like them have filled the caches the runs fill, the server's
// live heap grows by less than 1 KiB for each run of the soak, which is also less than 1 KiB for
// each of the 1,000 plans that wait at its end; and goleak, run inside the server against the
// goroutines it ran before the soak, finds none beyond them, so the waiting plans hold no
// goroutine and the goroutines come back to their count at the start.
func TestBackgroundRunsHoldNoMemory(t *testing.T) { //nolint:paralleltest // it measures one server's heap, so it runs with no other test beside it
	env := []string{runBoundsLeaksEnv + "=1"}
	if keep := os.Getenv(soakControlEnv); keep != "" {
		if _, err := strconv.Atoi(keep); err != nil {
			t.Fatalf("%s=%q: %v", soakControlEnv, keep, err)
		}
		env = append(env, runBoundsKeepEnv+"="+keep)
		t.Logf("c21 negative control: the server keeps %s bytes for each run it queues", keep)
	}
	if os.Getenv(soakHoldEnv) == "1" {
		env = append(env, runBoundsHoldEnv+"=1")
		t.Log("c21 negative control: the server starts a goroutine that never ends for each run it queues")
	}
	s := startRunServer(t, runSeed{issues: 300, targets: 8, spec: 8 << 10, comments: 60, roster: 15}, env...)
	ctx := testwait.Context(t)
	if _, err := s.feed(ctx, soakAhead, soakWarm, nil); err != nil {
		t.Fatalf("the runs that fill the caches: %v\n%s", err, s.outputTail())
	}
	s.settle(t)
	startGoroutines, marked := s.signalLeaks(t)
	if marked != "marked" {
		t.Fatalf("the server's goleak hook answered %q to its first signal, want marked", marked)
	}
	before := s.liveHeap(t)
	started := time.Now()
	planned, err := s.feed(ctx, soakAhead, soakRuns, nil)
	soaked := time.Since(started)
	if err != nil {
		t.Fatalf("the soak: %v\n%s", err, s.outputTail())
	}
	s.settle(t)
	after := s.liveHeap(t)
	endGoroutines, leaked := s.signalLeaks(t)
	states, err := s.states(ctx)
	if err != nil {
		t.Fatal(err)
	}
	perRun := float64(after-before) / float64(planned)
	t.Logf("c21: %d runs planned in %v (%.1f a second), %d plans waiting at the end; live heap %d KiB before and %d KiB after, %+.0f bytes a run (bound: under %d); goroutines %d before and %d after; goleak: %.2000s",
		planned, soaked.Round(time.Second), float64(planned)/soaked.Seconds(), states.total("waiting"), before>>10, after>>10, perRun, soakPerRun,
		startGoroutines, endGoroutines, leaked)

	if planned < soakRuns {
		t.Errorf("%d runs planned, want %d", planned, soakRuns)
	}
	if waiting := states.total("waiting"); waiting < soakWarm+soakRuns {
		t.Errorf("%d plans wait at the end of the soak, want %d", waiting, soakWarm+soakRuns)
	}
	if perRun >= soakPerRun {
		t.Errorf("the server's live heap grew %d KiB over %d runs, %.0f bytes a run, want under %d bytes a run",
			(after-before)>>10, planned, perRun, soakPerRun)
	}
	if leaked != "none" {
		t.Errorf("goleak found goroutines the server did not run before the soak (%d then, %d now): %.4000s", startGoroutines, endGoroutines, leaked)
	}
	if endGoroutines > startGoroutines {
		t.Errorf("the server runs %d goroutines after the soak, want at most the %d it ran before it", endGoroutines, startGoroutines)
	}
}
