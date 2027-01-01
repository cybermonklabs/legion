//go:build memory && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	agentClockFileEnv     = "DISPATCH_RUN_BOUNDS_TEST_AGENT_CLOCK_FILE"
	agentStuckProseEnv    = "DISPATCH_RUN_BOUNDS_TEST_AGENT_STUCK_PROSE"
	agentCallbackPanicEnv = "DISPATCH_RUN_BOUNDS_TEST_AGENT_CALLBACK_PANIC"

	agentStuckWords    = "(the harbour's stuck call)"
	agentPanicWords    = "(the harbour's planned panic)"
	agentCallbackWords = "(the harbour's callback panic)"

	agentStuckLine    = "run bounds test: a model call ignores its context\n"
	agentCallbackLine = "run bounds test: a model loop's callback panics\n"

	agentStuckGrace     = 30 * time.Second
	agentGaveUp         = "dispatch: a command-bar run's model call passed its deadline and did not return, so the agent gives up its lease"
	agentExits          = "dispatch: the agent gives up its goroutines and exits"
	agentPlanPanicked   = "dispatch: planning a change panicked"
	agentKilledUnended  = "AGENT_KILLED: the work on this run stopped three times without an end"
	agentKilledPanicked = "AGENT_KILLED: planning the change panicked"
	agentRoundBound     = 2 * time.Minute
	agentStopsToEnd     = 3
)

func init() {
	if !startedAsAgent() || !startedByMemoryServer() {
		return
	}
	clock, stuck, callback := parentSetting(agentClockFileEnv), parentSetting(agentStuckProseEnv), parentSetting(agentCallbackPanicEnv)
	if clock == "" && stuck == "" && callback == "" {
		return
	}
	shapeAgentForTest = func(agent *goingagent.Agent) {
		if clock != "" {
			agent.Now = (&fileClock{path: clock}).now
		}
		if stuck != "" || callback != "" {
			agent.Proser = &plantedProser{Proser: agent.Proser, stuck: stuck, callback: callback}
		}
	}
}

type fileClock struct {
	path string

	mu     sync.Mutex
	read   time.Time
	offset time.Duration
}

func (c *fileClock) now() time.Time {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.read) >= 20*time.Millisecond {
		c.read = now
		if text, err := os.ReadFile(c.path); err == nil {
			if offset, err := time.ParseDuration(strings.TrimSpace(string(text))); err == nil {
				c.offset = offset
			}
		}
	}
	return now.Add(c.offset)
}

func setAgentClock(t *testing.T, path string, offset time.Duration) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(offset.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

type plantedProser struct {
	goingagent.Proser
	stuck, callback string
}

func (p *plantedProser) Prose(ctx context.Context, bound going.Bound, system, input string, onText func(string) error) (going.Prosed, error) {
	switch {
	case p.callback != "" && strings.Contains(input, p.callback):
		return p.Proser.Prose(ctx, bound, system, input, func(string) error {
			fmt.Print(agentCallbackLine)
			panic("run bounds test: the planned panic of a model loop's callback")
		})
	case p.stuck != "" && strings.Contains(input, p.stuck):
		_, _ = p.Proser.Prose(context.WithoutCancel(ctx), bound, system, input, onText)
		fmt.Print(agentStuckLine)
		<-runBoundsHeld
	}
	return p.Proser.Prose(ctx, bound, system, input, onText)
}

type agentRun struct {
	state, reason string
	kills         int
	leased        bool
}

func (s *runServer) agentRuns(t *testing.T, ctx context.Context, ids []string) map[string]agentRun {
	t.Helper()
	rows, err := s.memory.database.Pool.Query(ctx, `select id::text, state, coalesce(stop_reason, ''), kills,
		coalesce(lease_ends_at > statement_timestamp(), false) from going_runs where id = any($1::uuid[])`, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	runs := map[string]agentRun{}
	for rows.Next() {
		var id string
		var run agentRun
		if err := rows.Scan(&id, &run.state, &run.reason, &run.kills, &run.leased); err != nil {
			t.Fatal(err)
		}
		runs[id] = run
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return runs
}

func told(runs map[string]agentRun, ids []string) string {
	shown := make([]string, len(ids))
	for i, id := range ids {
		run := runs[id]
		shown[i] = fmt.Sprintf("%s %s kills=%d leased=%t %q", id, run.state, run.kills, run.leased, run.reason)
	}
	return strings.Join(shown, "; ")
}

func (s *runServer) agentPIDs() []int {
	var pids []int
	for _, line := range dispatchlog.ServerLines(s.output.String()) {
		if named, ok := line.Field("pid"); ok && line.Message == agentStarted {
			if pid, err := strconv.Atoi(named); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

func (s *runServer) within(t *testing.T, bound time.Duration, what string, done func() (string, bool)) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		state, ok := done()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s: %s\n%s", what, bound, state, s.outputTail())
		}
		select {
		case <-s.exited:
			t.Fatalf("%s: the server exited: %s\n%s", what, state, s.outputTail())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *runServer) requireServing(t *testing.T) {
	t.Helper()
	select {
	case <-s.exited:
		t.Fatalf("the server process %d exited:\n%s", s.pid, s.outputTail())
	default:
	}
	answer, err := s.trySend(http.MethodGet, "/healthz", "", nil, nil)
	if err != nil || answer.status != http.StatusOK {
		t.Fatalf("the server process %d answers /healthz with %d, %v; want 200", s.pid, answer.status, err)
	}
}

// TestAStuckStepGivesUpItsLeaseAndTheAgentStartsAgain: four ask runs whose model call does not
// return, even once its context ends, hold the agent's four places. Each time the agent's clock
// passes their calls' deadline and the 30 s grace, the agent gives up each lease, counts each
// goroutine stuck and exits, and the server starts it again; the runs are claimed again, and each
// claim counts one stop of their work. The third time, the claim fails them AGENT_KILLED, and a
// fifth run that stayed queued behind them plans and waits. The server is one process all along,
// and each start of the agent is a new process.
func TestAStuckStepGivesUpItsLeaseAndTheAgentStartsAgain(t *testing.T) { //nolint:paralleltest // it counts one server's agent processes
	clock := filepath.Join(t.TempDir(), "agent-clock")
	setAgentClock(t, clock, 0)
	s := startRunServer(t, runSeed{targets: 1, spec: 1 << 10, comments: 2, roster: len(runBoundsPeople)},
		agentClockFileEnv+"="+clock, agentStuckProseEnv+"="+agentStuckWords)
	ctx := testwait.Context(t)
	key := s.targets[0].Key
	var stuck []string
	for _, login := range []string{"alice", "alice", "bob", "bob"} {
		id, err := s.queueLine(login, "ask", "What does "+key+" say about the harbour hull "+agentStuckWords, "")
		if err != nil {
			t.Fatal(err)
		}
		stuck = append(stuck, id)
	}
	stuckCalls := func(want int) func() (string, bool) {
		return func() (string, bool) {
			n := strings.Count(s.output.String(), agentStuckLine)
			return fmt.Sprintf("%d model calls stuck; %s", n, told(s.agentRuns(t, ctx, stuck), stuck)), n >= want
		}
	}
	s.within(t, agentRoundBound, "the four runs' model calls", stuckCalls(runBoundsPlaces))
	fifth, err := s.queueRun("carol", runBoundsWords(key), "")
	if err != nil {
		t.Fatal(err)
	}
	all := append(slices.Clone(stuck), fifth)
	if runs := s.agentRuns(t, ctx, all); runs[fifth].state != "queued" {
		t.Fatalf("the fifth run is not queued while four stuck runs hold the agent's places: %s", told(runs, all))
	}
	if pids := s.agentPIDs(); len(pids) != 1 {
		t.Fatalf("the server started %d agent processes before any call was stuck, want 1: %v", len(pids), pids)
	}
	var offset time.Duration
	for round := 1; round <= agentStopsToEnd; round++ {
		offset += going.ProseTime + agentStuckGrace + 2*time.Second
		setAgentClock(t, clock, offset)
		s.within(t, agentRoundBound, fmt.Sprintf("start %d of the agent, once its clock passed the stuck calls' deadline and grace", round+1),
			func() (string, bool) {
				return told(s.agentRuns(t, ctx, all), all), len(s.agentPIDs()) == round+1
			})
		if round == agentStopsToEnd {
			break
		}
		s.within(t, agentRoundBound, fmt.Sprintf("the four runs claimed again after exit %d of the agent", round), stuckCalls(runBoundsPlaces*(round+1)))
		runs := s.agentRuns(t, ctx, all)
		for _, id := range stuck {
			if run := runs[id]; run.state != "working" || run.kills != round {
				t.Fatalf("after exit %d of the agent: %s; want each stuck run working with %d stops counted", round, told(runs, all), round)
			}
		}
		if runs[fifth].state != "queued" {
			t.Fatalf("after exit %d of the agent the fifth run is not queued behind the four claimed again: %s", round, told(runs, all))
		}
	}
	s.within(t, agentRoundBound, "the stuck runs to fail and the fifth to plan", func() (string, bool) {
		runs := s.agentRuns(t, ctx, all)
		ended := runs[fifth].state == "waiting"
		for _, id := range stuck {
			ended = ended && runs[id].state == "failed"
		}
		return told(runs, all), ended
	})
	runs := s.agentRuns(t, ctx, all)
	for _, id := range stuck {
		if run := runs[id]; run.reason != agentKilledUnended || run.kills != agentStopsToEnd {
			t.Errorf("stuck run %s failed with %q and %d stops counted, want %q and %d", id, run.reason, run.kills, agentKilledUnended, agentStopsToEnd)
		}
	}
	output := s.output.String()
	if n := strings.Count(output, agentGaveUp); n != agentStopsToEnd*runBoundsPlaces {
		t.Errorf("the agents gave up %d leases of stuck calls, want %d", n, agentStopsToEnd*runBoundsPlaces)
	}
	if n := strings.Count(output, agentExits); n != agentStopsToEnd {
		t.Errorf("the agent exited %d times for its stuck goroutines, want %d", n, agentStopsToEnd)
	}
	pids := s.agentPIDs()
	if distinct := len(slices.Compact(slices.Sorted(slices.Values(pids)))); len(pids) != agentStopsToEnd+1 || distinct != len(pids) {
		t.Errorf("the server started the agent as processes %v, want %d distinct processes", pids, agentStopsToEnd+1)
	}
	s.requireServing(t)
	t.Logf("server process %d; agent processes %v; the fifth run %s %s", s.pid, pids, fifth, runs[fifth].state)
}

// TestAPanicInTheAgentStopsNoRequestOfTheServer: a run whose first decision panics in the agent's
// goroutine for it fails with "AGENT_KILLED: planning the change panicked", and an ask run whose model loop's text callback panics
// ends, while a run queued beside them plans and waits. The agent is the one process the server
// started, and the server, the process the test started, answers the next request.
func TestAPanicInTheAgentStopsNoRequestOfTheServer(t *testing.T) { //nolint:paralleltest // it counts one server's agent processes
	s := startRunServer(t, runSeed{targets: 1, spec: 1 << 10, comments: 2, roster: len(runBoundsPeople)},
		runBoundsAgentPanicEnv+"="+agentPanicWords, agentCallbackPanicEnv+"="+agentCallbackWords)
	ctx := testwait.Context(t)
	key := s.targets[0].Key
	first, _ := s.agentPID(t)
	panicking, err := s.queueRun("alice", runBoundsWords(key)+" "+agentPanicWords, "")
	if err != nil {
		t.Fatal(err)
	}
	callback, err := s.queueLine("bob", "ask", "What does "+key+" say about the harbour hull "+agentCallbackWords, "")
	if err != nil {
		t.Fatal(err)
	}
	beside, err := s.queueRun("carol", runBoundsWords(key), "")
	if err != nil {
		t.Fatal(err)
	}
	all := []string{panicking, callback, beside}
	s.within(t, agentRoundBound, "the three runs to end", func() (string, bool) {
		runs := s.agentRuns(t, ctx, all)
		for _, id := range all {
			if state := runs[id].state; state == "queued" || state == "working" {
				return told(runs, all), false
			}
		}
		return told(runs, all), true
	})
	runs := s.agentRuns(t, ctx, all)
	if run := runs[panicking]; run.state != "failed" || run.reason != agentKilledPanicked {
		t.Errorf("the run that panicked in its goroutine ended %s %q, want failed %q", run.state, run.reason, agentKilledPanicked)
	}
	if runs[beside].state != "waiting" {
		t.Errorf("the run beside the panics did not plan: %s", told(runs, all))
	}
	output := s.output.String()
	if !strings.Contains(output, agentPlanPanicked) {
		t.Error("the agent logged no recovered panic of a run's goroutine")
	}
	if !strings.Contains(output, agentCallbackLine) {
		t.Error("no model loop's callback panicked: the ask run's model sent no text")
	}
	if pids := s.agentPIDs(); !slices.Equal(pids, []int{first}) {
		t.Errorf("the server started the agent as process %d, and as processes %v by the panics' end; want the one process", first, pids)
	}
	s.requireServing(t)
	t.Logf("server process %d; agent process %d; %s", s.pid, first, told(runs, all))
}
