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
	// soakRuns is the runs of each of the soak's two batches that end with a plan that waits, and
	// soakWarm those of the runs before them that fill the caches the runs fill; the runs of the
	// other cases go beside them (soakSchedule). The approvals and their undoing change the issues
	// the runs list, and the server keeps a list answer for each state of them it answered
	// (listAnswerCacheBytes): its heap grows over the first 250 plans of the round and no more
	// after them.
	soakRuns = 1000
	soakWarm = 250
	// soakPerRun is the most the server's live heap may grow over the soak's second batch for
	// each of its plans that wait, so for each of its runs.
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
// process works Deep runs of 4 people, its run places kept full (soakDriver). Beside the runs that
// end with a plan that waits for its person, each person's runs go through the other cases of
// soakSchedule: a plan the person approves, which writes its change and ends the run done, then a
// follow-up of that run whose plan waits; a run the person stops while its first decision is in
// flight; a run that spends the model calls of its level and stops at that bound of R10; a run
// that reads a spec of about 1 MiB, the most one read answers; a run that loses its lease, is
// claimed again and waits; and a run at whose first decision the agent panics, which fails. Each
// run ends as its case says. After 250 plans that fill the caches the runs fill (soakWarm), two
// equal batches follow, each until 1,000 more plans wait. Over the second batch, the live heap of
// the server outside its document rooms and its caches, at rest with the rooms closed as c26
// reads it (rest), and the live heap of its agent, grow by less than 1 KiB for each of its plans,
// so by less than 1 KiB for each run of it. The first batch takes what fills once and holds: a
// database connection keeps the context of its last statement, and a cache entry or a
// connection's statements fill up to their bounds. A heap that grows with the runs grows over
// both batches. goleak, run inside each process against the goroutines it ran after the warming,
// finds none beyond them at the end; the server's goroutines that serve no agent call come back
// to their count after the warming, and at most soakAgentCalls serve one. The rooms and the caches
// are left out as c26 leaves them out or fills them: dispatch://INFRA-179 bounds the rooms, and a
// share of the memory limit bounds each cache (soakCaches). The agent is the one process the
// server started for the whole test, so no restart of it gave back what the runs held, and its
// panics did not end it.
func TestBackgroundRunsHoldNoMemory(t *testing.T) { //nolint:paralleltest // it measures one server's heap, so it runs with no other test beside it
	env := append([]string{runBoundsLeaksEnv + "=1", "GODEBUG=memprofilerate=" + strconv.Itoa(soakProfileRate),
		runBoundsAgentPanicEnv + "=" + soakPanicWords}, soakControls(t)...)
	s := startRunServer(t, runSeed{issues: 300, targets: 8, spec: 8 << 10, comments: 60, roster: 15}, env...)
	driver := newSoakDriver(t, s)
	ctx := testwait.Context(t)
	if err := driver.drive(ctx, soakAhead, soakWarm); err != nil {
		t.Fatalf("the runs that fill the caches: %v\n%s", err, s.outputTail())
	}
	warm := s.soakReading(t, driver)
	for process, line := range map[string]leakLine{runBoundsServer: warm.server, runBoundsAgent: warm.agent} {
		if line.verdict != "marked" {
			t.Fatalf("the %s's goleak hook answered %q to its first signal, want marked", process, line.verdict)
		}
	}
	agent, _ := s.agentPID(t)
	readings := []soakReading{warm}
	var soaked time.Duration
	for batch := range 2 {
		started := time.Now()
		if err := driver.drive(ctx, soakAhead, soakRuns); err != nil {
			t.Fatalf("batch %d of the soak: %v\n%s", batch+1, err, s.outputTail())
		}
		soaked += time.Since(started)
		readings = append(readings, s.soakReading(t, driver))
	}
	first, last := readings[1], readings[2]
	agentAfter, agents := s.agentPID(t)
	states, err := s.states(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ran := last.runs - warm.runs
	t.Logf("c21: %d runs ended in %v (%.1f a second), %d of them with a plan that waits; %d plans waiting at the end, %d agent processes started",
		ran, soaked.Round(time.Second), float64(ran)/soaked.Seconds(), last.plans-warm.plans, states.total("waiting"), agents)
	t.Logf("c21: the runs of the warming and the soak by case: %s", driver.words())
	for batch, reading := range readings[1:] {
		before := readings[batch]
		plans := reading.plans - before.plans
		t.Logf("c21: batch %d, %d runs with %d plans that wait: the server's live heap outside the rooms and the caches %d KiB before and %d KiB after, %+.0f bytes a plan (bound over batch 2: under %d); outside the rooms %d KiB before and %d KiB after; the rooms %d KiB before and %d KiB after; the caches %s before and %s after; the agent's live heap %d KiB before and %d KiB after, %+.0f bytes a plan",
			batch+1, reading.runs-before.runs, plans, before.outside>>10, reading.outside>>10, float64(reading.outside-before.outside)/float64(max(1, plans)), soakPerRun,
			before.rest.outside>>10, reading.rest.outside>>10, before.rest.rooms>>10, reading.rest.rooms>>10, before.cached.words, reading.cached.words,
			before.agent.live>>10, reading.agent.live>>10, float64(reading.agent.live-before.agent.live)/float64(max(1, plans)))
		t.Logf("c21: batch %d: the server's heap grew most at %s", batch+1, heapGrowth(before.sites, reading.sites, 12))
	}
	t.Logf("c21: the server's goroutines %d after the warming and %d at the end, and %d and %d serving an agent call; goleak: %.2000s",
		warm.server.goroutines, last.server.goroutines, warm.server.agentCalls, last.server.agentCalls, last.server.verdict)
	t.Logf("c21: the agent's goroutines %d after the warming and %d at the end; goleak: %.2000s", warm.agent.goroutines, last.agent.goroutines, last.agent.verdict)

	for batch, reading := range readings[1:] {
		if plans := reading.plans - readings[batch].plans; plans < soakRuns {
			t.Errorf("%d runs of batch %d ended with a plan that waits, want %d", plans, batch+1, soakRuns)
		}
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
	planned := last.plans - first.plans
	for _, bound := range []struct {
		process    string
		heap       string
		grew       int64
		start, end leakLine
	}{
		{runBoundsServer, "live heap outside the rooms and the caches", last.outside - first.outside, warm.server, last.server},
		{runBoundsAgent, "live heap", last.agent.live - first.agent.live, warm.agent, last.agent},
	} {
		if perRun := float64(bound.grew) / float64(max(1, planned)); perRun >= soakPerRun {
			t.Errorf("the %s's %s grew %d KiB over batch 2, %d runs with %d plans that wait, %.0f bytes a plan, want under %d bytes",
				bound.process, bound.heap, bound.grew>>10, last.runs-first.runs, planned, perRun, soakPerRun)
		}
		if bound.end.verdict != "none" {
			t.Errorf("goleak found goroutines the %s did not run after the warming (%d then, %d now): %.4000s",
				bound.process, bound.start.goroutines, bound.end.goroutines, bound.end.verdict)
		}
		if bound.end.goroutines > bound.start.goroutines {
			t.Errorf("the %s runs %d goroutines that serve no agent call after the soak, want at most the %d it ran after the warming",
				bound.process, bound.end.goroutines, bound.start.goroutines)
		}
		if bound.end.agentCalls > soakAgentCalls {
			t.Errorf("the %s runs %d goroutines that serve an agent call after the soak, want at most %d",
				bound.process, bound.end.agentCalls, soakAgentCalls)
		}
	}
}

// soakReading is what c21 reads of the server and its agent once a part of the soak has ended:
// the runs and the plans that wait so far, the server's heap at rest and what its caches hold,
// its heap by site, and the leak line of each process.
type soakReading struct {
	runs, plans   int
	rest          runRest
	cached        cachedBytes
	outside       int64
	sites         map[string]int64
	server, agent leakLine
}

func (s *runServer) soakReading(t *testing.T, driver *soakDriver) soakReading {
	t.Helper()
	read := soakReading{runs: driver.total(), plans: driver.waiting(), rest: s.rest(t)}
	read.cached = s.cacheBytes(t)
	read.outside = read.rest.outside - read.cached.total
	read.sites = s.heapSites(t)
	read.server, read.agent = s.signalLeaks(t, runBoundsServer), s.signalLeaks(t, runBoundsAgent)
	return read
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
