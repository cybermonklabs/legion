//go:build memory && testhooks

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The soak of c21.
const (
	// soakRuns is the runs of the soak that end with a plan that waits, and soakWarm those of the
	// runs before it that fill the caches the runs fill; the runs of the other cases go beside
	// them (soakSchedule). The approvals and their undoing change the issues the runs list, and
	// the server keeps a list answer for each state of them it answered (listAnswerCacheBytes):
	// its heap grows over the first 250 plans of the round and no more after them.
	soakRuns = 1000
	soakWarm = 250
	// soakPerRun is the most the server's live heap may grow for each plan that waits at the
	// soak's end, so for each run of the soak.
	soakPerRun = 1 << 10
	// soakAhead is the runs each person holds queued or working while the soak feeds the server:
	// under the 20 a person may queue.
	soakAhead = 8
	// soakProfileRate is the bytes of allocation between two samples of the server's heap
	// profile: fine enough that the profile names what grew by a kilobyte a run.
	soakProfileRate = 4096
	// soakAgentCalls is the most goroutines that serve a call of the server's agent (agentCall)
	// the server may run at the soak's end: the idle agent's claim and its renewal, two each.
	soakAgentCalls = 4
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
// goroutine bounds (check c21, in its form of version 85 with E7's cases). The server's agent
// process works Deep runs of 4 people, its run places kept full (soakDriver), until 1,000 of them
// end with a plan that waits for its person. Beside them, each person's runs go through the other
// cases of soakSchedule: a plan the person approves, which writes its change and ends the run
// done, then a follow-up of that run whose plan waits; a run the person stops while its first
// decision is in flight; a run that spends the model calls of its level and stops at that bound
// of R10; a run that reads a spec of about 1 MiB, the most one read answers; a run that loses its
// lease, is claimed again and waits; and a run at whose first decision the agent panics, which
// fails. Each run ends as its case says. After 250 plans of runs like them have filled the
// caches the runs fill (soakWarm), the live heap of the server outside its document rooms and its
// caches, at rest with the rooms closed as c26 reads it (rest), and the live heap of its agent,
// grow by less than 1 KiB for each of the 1,000 plans that wait at the soak's end, so by less
// than 1 KiB for each run of it; and goleak, run inside each of them against the goroutines it
// ran before the soak, finds none beyond them, so the ended runs and waiting plans hold no
// goroutine and the goroutines come back to their count at the start. The rooms and the caches
// are left out as c26 leaves them out or fills them: dispatch://INFRA-179 bounds the rooms, a
// share of the memory limit bounds each cache (soakCaches), and a document the cache holds at the
// soak's end and not at its start, as the spec of about 1 MiB can be, weighs more than a kilobyte
// a run. The agent is the one process the server started for the whole test, so no restart of it
// gave back what the runs held, and its panics did not end it.
func TestBackgroundRunsHoldNoMemory(t *testing.T) { //nolint:paralleltest // it measures one server's heap, so it runs with no other test beside it
	env := append([]string{runBoundsLeaksEnv + "=1", "GODEBUG=memprofilerate=" + strconv.Itoa(soakProfileRate),
		runBoundsAgentPanicEnv + "=" + soakPanicWords}, soakControls(t)...)
	s := startRunServer(t, runSeed{issues: 300, targets: 8, spec: 8 << 10, comments: 60, roster: 15}, env...)
	driver := newSoakDriver(t, s)
	ctx := testwait.Context(t)
	if err := driver.drive(ctx, soakAhead, soakWarm); err != nil {
		t.Fatalf("the runs that fill the caches: %v\n%s", err, s.outputTail())
	}
	warmRuns, warmPlans := driver.total(), driver.waiting()
	restBefore := s.rest(t)
	cachedBefore := s.cacheBytes(t)
	serverStart, agentStart := s.signalLeaks(t, runBoundsServer), s.signalLeaks(t, runBoundsAgent)
	for process, line := range map[string]leakLine{runBoundsServer: serverStart, runBoundsAgent: agentStart} {
		if line.verdict != "marked" {
			t.Fatalf("the %s's goleak hook answered %q to its first signal, want marked", process, line.verdict)
		}
	}
	agent, _ := s.agentPID(t)
	before := restBefore.outside - cachedBefore.total
	sitesBefore := s.heapSites(t)
	started := time.Now()
	err := driver.drive(ctx, soakAhead, soakRuns)
	soaked := time.Since(started)
	if err != nil {
		t.Fatalf("the soak: %v\n%s", err, s.outputTail())
	}
	ran, planned := driver.total()-warmRuns, driver.waiting()-warmPlans
	restAfter := s.rest(t)
	cachedAfter := s.cacheBytes(t)
	after := restAfter.outside - cachedAfter.total
	sitesAfter := s.heapSites(t)
	serverEnd, agentEnd := s.signalLeaks(t, runBoundsServer), s.signalLeaks(t, runBoundsAgent)
	agentAfter, agents := s.agentPID(t)
	states, err := s.states(ctx)
	if err != nil {
		t.Fatal(err)
	}
	serverPerRun := float64(after-before) / float64(max(1, planned))
	agentPerRun := float64(agentEnd.live-agentStart.live) / float64(max(1, planned))
	t.Logf("c21: %d runs ended in %v (%.1f a second), %d of them with a plan that waits; %d plans waiting at the end, %d agent processes started",
		ran, soaked.Round(time.Second), float64(ran)/soaked.Seconds(), planned, states.total("waiting"), agents)
	t.Logf("c21: the runs of the warming and the soak by case: %s", driver.words())
	t.Logf("c21: the server's live heap outside the rooms and the caches %d KiB before and %d KiB after, %+.0f bytes a waiting plan (bound: under %d); outside the rooms %d KiB before and %d KiB after; the rooms %d KiB before and %d KiB after; the caches %s before and %s after; goroutines %d before and %d after, and %d and %d serving an agent call; goleak: %.2000s",
		before>>10, after>>10, serverPerRun, soakPerRun, restBefore.outside>>10, restAfter.outside>>10, restBefore.rooms>>10, restAfter.rooms>>10,
		cachedBefore.words, cachedAfter.words, serverStart.goroutines, serverEnd.goroutines, serverStart.agentCalls, serverEnd.agentCalls, serverEnd.verdict)
	t.Logf("c21: the server's heap grew most at %s", heapGrowth(sitesBefore, sitesAfter, 12))
	t.Logf("c21: the agent's live heap %d KiB before and %d KiB after, %+.0f bytes a waiting plan (bound: under %d); goroutines %d before and %d after; goleak: %.2000s",
		agentStart.live>>10, agentEnd.live>>10, agentPerRun, soakPerRun, agentStart.goroutines, agentEnd.goroutines, agentEnd.verdict)

	if planned < soakRuns {
		t.Errorf("%d runs of the soak ended with a plan that waits, want %d", planned, soakRuns)
	}
	for _, kind := range soakSchedule {
		if driver.ended[kind] == 0 {
			t.Errorf("no run of the soak's case %s ended, want each case of the round", kind)
		}
	}
	if driver.ended[soakFollow] == 0 {
		t.Errorf("no run of the soak followed up an approved run")
	}
	if waiting := states.total("waiting"); waiting != driver.waiting() {
		t.Errorf("%d plans wait at the end of the soak, want the %d of the runs whose case ends so", waiting, driver.waiting())
	}
	if agentAfter != agent || agents != 1 {
		t.Errorf("the server started %d agent processes, the last %d where the soak began with %d, want the one agent for the whole test", agents, agentAfter, agent)
	}
	for _, bound := range []struct {
		process    string
		heap       string
		perRun     float64
		grew       int64
		start, end leakLine
	}{
		{runBoundsServer, "live heap outside the rooms and the caches", serverPerRun, after - before, serverStart, serverEnd},
		{runBoundsAgent, "live heap", agentPerRun, agentEnd.live - agentStart.live, agentStart, agentEnd},
	} {
		if bound.perRun >= soakPerRun {
			t.Errorf("the %s's %s grew %d KiB over %d runs with %d waiting plans, %.0f bytes a waiting plan, want under %d bytes",
				bound.process, bound.heap, bound.grew>>10, ran, planned, bound.perRun, soakPerRun)
		}
		if bound.end.verdict != "none" {
			t.Errorf("goleak found goroutines the %s did not run before the soak (%d then, %d now): %.4000s",
				bound.process, bound.start.goroutines, bound.end.goroutines, bound.end.verdict)
		}
		if bound.end.goroutines > bound.start.goroutines {
			t.Errorf("the %s runs %d goroutines that serve no agent call after the soak, want at most the %d it ran before it",
				bound.process, bound.end.goroutines, bound.start.goroutines)
		}
		if bound.end.agentCalls > soakAgentCalls {
			t.Errorf("the %s runs %d goroutines that serve an agent call after the soak, want at most %d",
				bound.process, bound.end.agentCalls, soakAgentCalls)
		}
	}
}

// soakCaches is the caches /metrics names, whose bounds are shares of the server's memory
// limit (envoy_dispatch_cache_bytes): c26 measures the heap with them full.
var soakCaches = []string{"read", "display_tree", "list_answer", "comment_list", "github_conditional"}

// cachedBytes is the bytes the server says its caches hold, all of them and each in words.
type cachedBytes struct {
	total int64
	words string
}

// cacheBytes reads the bytes each cache of soakCaches holds from the server's /metrics, and fails
// where /metrics does not name one of them.
func (s *runServer) cacheBytes(t *testing.T) cachedBytes {
	t.Helper()
	answer, err := http.Get(s.base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	if err != nil || answer.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics: %d %v", answer.StatusCode, err)
	}
	held := map[string]float64{}
	for _, match := range soakCacheSample.FindAllStringSubmatch(string(body), -1) {
		value, err := strconv.ParseFloat(match[2], 64)
		if err != nil {
			t.Fatalf("the sample of the %s cache in /metrics: %v", match[1], err)
		}
		held[match[1]] = value
	}
	var cached cachedBytes
	var words []string
	for _, name := range soakCaches {
		bytes, named := held[name]
		if !named {
			t.Fatalf("/metrics names no envoy_dispatch_cache_bytes of the %s cache, so the soak cannot leave it out: %v", name, held)
		}
		cached.total += int64(bytes)
		words = append(words, fmt.Sprintf("%s %d KiB", name, int64(bytes)>>10))
	}
	cached.words = strings.Join(words, ", ")
	return cached
}

var soakCacheSample = regexp.MustCompile(`(?m)^envoy_dispatch_cache_bytes\{cache="(\w+)"\} (\S+)$`)
