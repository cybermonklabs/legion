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

const (
	soakRuns        = 1000
	soakWarm        = 400
	soakSettle      = 100
	soakPerRun      = 1 << 10
	soakAhead       = 8
	soakProfileRate = 4096
	soakAgentCalls  = 4
)

const (
	soakControlEnv      = "RUN_BOUNDS_TEST_KEEP_PER_RUN"
	soakHoldEnv         = "RUN_BOUNDS_TEST_HOLD_GOROUTINE"
	soakAgentControlEnv = "RUN_BOUNDS_TEST_AGENT_KEEP_PER_RUN"
	soakAgentHoldEnv    = "RUN_BOUNDS_TEST_AGENT_HOLD_GOROUTINE"
)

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
// run ends as its case says. After 400 plans that fill the caches the runs fill (soakWarm), a
// rest as the readings take it closes the document rooms, and 100 more plans (soakSettle) fill
// what the runs fill only after the rooms closed once: the read cache and the blocks rendered from
// stored documents. Then the measured batch runs until 1,000 more plans wait (soakRuns). From the
// settling batch on, the round (soakMeasured) puts each case of soakSchedule other than waits once
// among 30 runs that wait, so the measured batch holds fewer of those cases than the warming's
// round would, and more than 20 of each. Over the measured batch, the live heap of the server
// outside its document rooms and its caches, at rest with the rooms closed as c26 reads it (rest),
// and the live heap of its agent, grow by less than 1 KiB for each of its plans, so by less than
// 1 KiB for each run of it. The warming and the settling batch take what fills once and holds: a
// database connection keeps the context of its last statement, and a cache entry or a
// connection's statements fill up to their bounds. A heap that grows with the runs grows over the
// measured batch. goleak, run inside each process against the goroutines it ran after the
// settling batch, finds none beyond them at the end; the server's goroutines that serve no agent
// call come back to their count after the settling batch, and at most soakAgentCalls serve one.
// The rooms and the caches are left out as c26 leaves them out or fills them: dispatch://INFRA-179
// bounds the rooms, and a share of the memory limit bounds each cache (soakCaches). The agent is
// the one process the server started for the whole test, so no restart of it gave back what the
// runs held, and its panics did not end it.
func TestBackgroundRunsHoldNoMemory(t *testing.T) { //nolint:paralleltest // it measures one server's heap, so it runs with no other test beside it
	began := time.Now()
	env := append([]string{runBoundsLeaksEnv + "=1", "GODEBUG=memprofilerate=" + strconv.Itoa(soakProfileRate),
		runBoundsAgentPanicEnv + "=" + soakPanicWords}, soakControls(t)...)
	s := startRunServer(t, runSeed{issues: 300, targets: 8, spec: 8 << 10, comments: 60, roster: 15}, env...)
	launched := time.Since(began)
	driver := newSoakDriver(t, s)
	ctx := testwait.Context(t)
	setUp := time.Since(began)
	if err := driver.drive(ctx, soakAhead, soakWarm); err != nil {
		t.Fatalf("the runs that fill the caches: %v\n%s", err, s.outputTail())
	}
	warming := time.Since(began) - setUp
	resting := time.Now()
	warmRest := s.rest(t)
	rested := time.Since(resting)
	warmRuns, warmed := driver.total(), driver.tally()
	driver.schedule = soakMeasured
	settling := time.Now()
	if err := driver.drive(ctx, soakAhead, soakSettle); err != nil {
		t.Fatalf("the settling batch of the soak: %v\n%s", err, s.outputTail())
	}
	settlingTook := time.Since(settling)
	settled := s.soakReading(t, driver)
	for process, line := range map[string]leakLine{runBoundsServer: settled.server, runBoundsAgent: settled.agent} {
		if line.verdict != "marked" {
			t.Fatalf("the %s's goleak hook answered %q to its first signal, want marked", process, line.verdict)
		}
	}
	agent, _ := s.agentPID(t)
	settledTally := driver.tally()
	started := time.Now()
	if err := driver.drive(ctx, soakAhead, soakRuns); err != nil {
		t.Fatalf("the measured batch of the soak: %v\n%s", err, s.outputTail())
	}
	soaked := time.Since(started)
	last := s.soakReading(t, driver)
	agentAfter, agents := s.agentPID(t)
	states, err := s.states(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ran, planned := last.runs-settled.runs, last.plans-settled.plans
	t.Logf("c21: %d runs ended in %v (%.1f a second), %d of them with a plan that waits; %d plans waiting at the end, %d agent processes started",
		ran, soaked.Round(time.Second), float64(ran)/soaked.Seconds(), planned, states.total("waiting"), agents)
	t.Logf("c21: the runs by case, of the warming: %s; of the settling batch: %s; of the measured batch: %s",
		warmed.words(soakTally{}), settledTally.words(warmed), driver.tally().words(settledTally))
	t.Logf("c21: the seconds of the soak: set-up %.1f (the server %.1f, the driver's issues %.1f); warming %.1f (%d runs); warm rest %.1f (%s); settling batch %.1f (%d runs); settled reading %.1f (%s); measured batch %.1f (%d runs); last reading %.1f (%s); %.1f in all before the checks and the clean-up",
		setUp.Seconds(), launched.Seconds(), (setUp - launched).Seconds(), warming.Seconds(), warmRuns, rested.Seconds(), warmRest.took,
		settlingTook.Seconds(), settled.runs-warmRuns, settled.took.Seconds(), settled.tookWords, soaked.Seconds(), ran, last.took.Seconds(), last.tookWords,
		time.Since(began).Seconds())
	t.Logf("c21: the measured batch, %d runs with %d plans that wait: the server's live heap outside the rooms and the caches %d KiB before and %d KiB after, %+.0f bytes a plan (bound: under %d); outside the rooms %d KiB before and %d KiB after; the rooms %d KiB before and %d KiB after; the caches %s before and %s after; the agent's live heap %d KiB before and %d KiB after, %+.0f bytes a plan",
		ran, planned, settled.outside>>10, last.outside>>10, float64(last.outside-settled.outside)/float64(max(1, planned)), soakPerRun,
		settled.rest.outside>>10, last.rest.outside>>10, settled.rest.rooms>>10, last.rest.rooms>>10, settled.cached.words, last.cached.words,
		settled.agent.live>>10, last.agent.live>>10, float64(last.agent.live-settled.agent.live)/float64(max(1, planned)))
	t.Logf("c21: the measured batch: the server's heap grew most at %s", heapGrowth(settled.sites, last.sites, 12))
	t.Logf("c21: the server's goroutines %d after the settling batch and %d at the end, and %d and %d serving an agent call; goleak: %.2000s",
		settled.server.goroutines, last.server.goroutines, settled.server.agentCalls, last.server.agentCalls, last.server.verdict)
	t.Logf("c21: the agent's goroutines %d after the settling batch and %d at the end; goleak: %.2000s", settled.agent.goroutines, last.agent.goroutines, last.agent.verdict)

	if planned < soakRuns {
		t.Errorf("%d runs of the measured batch ended with a plan that waits, want %d", planned, soakRuns)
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
		grew       int64
		start, end leakLine
	}{
		{runBoundsServer, "live heap outside the rooms and the caches", last.outside - settled.outside, settled.server, last.server},
		{runBoundsAgent, "live heap", last.agent.live - settled.agent.live, settled.agent, last.agent},
	} {
		if perRun := float64(bound.grew) / float64(max(1, planned)); perRun >= soakPerRun {
			t.Errorf("the %s's %s grew %d KiB over the measured batch, %d runs with %d plans that wait, %.0f bytes a plan, want under %d bytes",
				bound.process, bound.heap, bound.grew>>10, ran, planned, perRun, soakPerRun)
		}
		if bound.end.verdict != "none" {
			t.Errorf("goleak found goroutines the %s did not run after the settling batch (%d then, %d now): %.4000s",
				bound.process, bound.start.goroutines, bound.end.goroutines, bound.end.verdict)
		}
		if bound.end.goroutines > bound.start.goroutines {
			t.Errorf("the %s runs %d goroutines that serve no agent call after the soak, want at most the %d it ran after the settling batch",
				bound.process, bound.end.goroutines, bound.start.goroutines)
		}
		if bound.end.agentCalls > soakAgentCalls {
			t.Errorf("the %s runs %d goroutines that serve an agent call after the soak, want at most %d",
				bound.process, bound.end.agentCalls, soakAgentCalls)
		}
	}
}

type soakReading struct {
	runs, plans   int
	rest          runRest
	cached        cachedBytes
	outside       int64
	sites         map[string]int64
	server, agent leakLine
	took          time.Duration
	tookWords     string
}

func (s *runServer) soakReading(t *testing.T, driver *soakDriver) soakReading {
	t.Helper()
	began := time.Now()
	read := soakReading{runs: driver.total(), plans: driver.waiting(), rest: s.rest(t)}
	rested := time.Now()
	read.cached = s.cacheBytes(t)
	read.outside = read.rest.outside - read.cached.total
	read.sites = s.heapSites(t)
	sited := time.Now()
	read.server = s.signalLeaks(t, runBoundsServer)
	signalled := time.Now()
	read.agent = s.signalLeaks(t, runBoundsAgent)
	read.took = time.Since(began)
	read.tookWords = fmt.Sprintf("rest %.1f: %s; caches and heap sites %.1f; the server's leak signal %.1f; the agent's leak signal %.1f",
		rested.Sub(began).Seconds(), read.rest.took, sited.Sub(rested).Seconds(), signalled.Sub(sited).Seconds(), time.Since(signalled).Seconds())
	return read
}

var soakCaches = []string{"read", "display_tree", "list_answer", "comment_list", "github_conditional"}

type cachedBytes struct {
	total int64
	words string
}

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
