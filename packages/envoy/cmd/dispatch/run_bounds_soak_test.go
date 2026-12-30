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
	// soakProfileRate is the bytes of allocation between two samples of the server's heap
	// profile: fine enough that the profile names what grew by a kilobyte a run.
	soakProfileRate = 4096
)

// soakControlEnv, set to a number of bytes, runs c21's negative control: the server keeps that
// many bytes for each run it queues (runBoundsKeepEnv), and the heap assertion is to fail.
// soakHoldEnv, set to 1, runs the control of its goroutine bound: the server starts a goroutine
// that never ends for each run it queues (runBoundsHoldEnv), and goleak is to find them.
// soakAgentControlEnv and soakAgentHoldEnv are the same controls for the agent process, which
// keeps the bytes or starts the goroutine for each run it claims (runBoundsAgentKeepEnv,
// runBoundsAgentHoldEnv).
const (
	soakControlEnv      = "RUN_BOUNDS_TEST_KEEP_PER_RUN"
	soakHoldEnv         = "RUN_BOUNDS_TEST_HOLD_GOROUTINE"
	soakAgentControlEnv = "RUN_BOUNDS_TEST_AGENT_KEEP_PER_RUN"
	soakAgentHoldEnv    = "RUN_BOUNDS_TEST_AGENT_HOLD_GOROUTINE"
)

// soakControls is the server's settings that the controls the test's environment names set.
func soakControls(t *testing.T) []string {
	t.Helper()
	var env []string
	for _, control := range []struct{ test, server, process string }{
		{soakControlEnv, runBoundsKeepEnv, "the server keeps %s bytes for each run it queues"},
		{soakAgentControlEnv, runBoundsAgentKeepEnv, "the agent keeps %s bytes for each run it claims"},
	} {
		if keep := os.Getenv(control.test); keep != "" {
			if _, err := strconv.Atoi(keep); err != nil {
				t.Fatalf("%s=%q: %v", control.test, keep, err)
			}
			env = append(env, control.server+"="+keep)
			t.Logf("c21 negative control: "+control.process, keep)
		}
	}
	for _, control := range []struct{ test, server, process string }{
		{soakHoldEnv, runBoundsHoldEnv, "the server starts a goroutine that never ends for each run it queues"},
		{soakAgentHoldEnv, runBoundsAgentHoldEnv, "the agent starts a goroutine that never ends for each run it claims"},
	} {
		if os.Getenv(control.test) == "1" {
			env = append(env, control.server+"=1")
			t.Log("c21 negative control: " + control.process)
		}
	}
	return env
}

// TestBackgroundRunsHoldNoMemory: finished runs and waiting plans stay within the heap and
// goroutine bounds (check c21, in its form of version 85). The server's agent process plans 1,000
// Deep runs of 4 people, its run places kept full (runServer.feed), and each run ends with a plan
// that waits for its person. After 40 runs like them have filled the caches the runs fill, the
// live heap of the server, and that of its agent, grows by less than 1 KiB for each run of the
// soak, which is also less than 1 KiB for each of the 1,000 plans that wait at its end; and
// goleak, run inside each of them against the goroutines it ran before the soak, finds none beyond
// them, so the waiting plans hold no goroutine and the goroutines come back to their count at the
// start. The agent is the one process the server started for the whole test, so no restart of it
// gave back what the runs held.
func TestBackgroundRunsHoldNoMemory(t *testing.T) { //nolint:paralleltest // it measures one server's heap, so it runs with no other test beside it
	env := append([]string{runBoundsLeaksEnv + "=1", "GODEBUG=memprofilerate=" + strconv.Itoa(soakProfileRate)}, soakControls(t)...)
	s := startRunServer(t, runSeed{issues: 300, targets: 8, spec: 8 << 10, comments: 60, roster: 15}, env...)
	ctx := testwait.Context(t)
	if _, err := s.feed(ctx, soakAhead, soakWarm, nil); err != nil {
		t.Fatalf("the runs that fill the caches: %v\n%s", err, s.outputTail())
	}
	s.settle(t)
	serverStart, agentStart := s.signalLeaks(t, runBoundsServer), s.signalLeaks(t, runBoundsAgent)
	for process, line := range map[string]leakLine{runBoundsServer: serverStart, runBoundsAgent: agentStart} {
		if line.verdict != "marked" {
			t.Fatalf("the %s's goleak hook answered %q to its first signal, want marked", process, line.verdict)
		}
	}
	agent, _ := s.agentPID(t)
	before := s.liveHeap(t)
	sitesBefore := s.heapSites(t)
	started := time.Now()
	planned, err := s.feed(ctx, soakAhead, soakRuns, nil)
	soaked := time.Since(started)
	if err != nil {
		t.Fatalf("the soak: %v\n%s", err, s.outputTail())
	}
	s.settle(t)
	after := s.liveHeap(t)
	sitesAfter := s.heapSites(t)
	serverEnd, agentEnd := s.signalLeaks(t, runBoundsServer), s.signalLeaks(t, runBoundsAgent)
	agentAfter, agents := s.agentPID(t)
	states, err := s.states(ctx)
	if err != nil {
		t.Fatal(err)
	}
	serverPerRun := float64(after-before) / float64(planned)
	agentPerRun := float64(agentEnd.live-agentStart.live) / float64(planned)
	t.Logf("c21: %d runs planned in %v (%.1f a second), %d plans waiting at the end, %d agent processes started",
		planned, soaked.Round(time.Second), float64(planned)/soaked.Seconds(), states.total("waiting"), agents)
	t.Logf("c21: the server's live heap %d KiB before and %d KiB after, %+.0f bytes a run (bound: under %d); goroutines %d before and %d after; goleak: %.2000s",
		before>>10, after>>10, serverPerRun, soakPerRun, serverStart.goroutines, serverEnd.goroutines, serverEnd.verdict)
	t.Logf("c21: the server's heap grew most at %s", heapGrowth(sitesBefore, sitesAfter, 12))
	t.Logf("c21: the agent's live heap %d KiB before and %d KiB after, %+.0f bytes a run (bound: under %d); goroutines %d before and %d after; goleak: %.2000s",
		agentStart.live>>10, agentEnd.live>>10, agentPerRun, soakPerRun, agentStart.goroutines, agentEnd.goroutines, agentEnd.verdict)

	if planned < soakRuns {
		t.Errorf("%d runs planned, want %d", planned, soakRuns)
	}
	if waiting := states.total("waiting"); waiting < soakWarm+soakRuns {
		t.Errorf("%d plans wait at the end of the soak, want %d", waiting, soakWarm+soakRuns)
	}
	if agentAfter != agent || agents != 1 {
		t.Errorf("the server started %d agent processes, the last %d where the soak began with %d, want the one agent for the whole test", agents, agentAfter, agent)
	}
	for _, bound := range []struct {
		process    string
		perRun     float64
		grew       int64
		start, end leakLine
	}{
		{runBoundsServer, serverPerRun, after - before, serverStart, serverEnd},
		{runBoundsAgent, agentPerRun, agentEnd.live - agentStart.live, agentStart, agentEnd},
	} {
		if bound.perRun >= soakPerRun {
			t.Errorf("the %s's live heap grew %d KiB over %d runs, %.0f bytes a run, want under %d bytes a run",
				bound.process, bound.grew>>10, planned, bound.perRun, soakPerRun)
		}
		if bound.end.verdict != "none" {
			t.Errorf("goleak found goroutines the %s did not run before the soak (%d then, %d now): %.4000s",
				bound.process, bound.start.goroutines, bound.end.goroutines, bound.end.verdict)
		}
		if bound.end.goroutines > bound.start.goroutines {
			t.Errorf("the %s runs %d goroutines after the soak, want at most the %d it ran before it",
				bound.process, bound.end.goroutines, bound.start.goroutines)
		}
	}
}
