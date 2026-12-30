package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// boundProse stands in for the command-bar model and keeps the bound of each call it takes.
type boundProse struct {
	titles string
	fault  agentloop.Fault
	bounds chan changeplan.Bound
}

func (p *boundProse) Write(_ context.Context, bound changeplan.Bound, _, _ string) (changeplan.Written, error) {
	p.bounds <- bound
	if p.fault != "" {
		return changeplan.Written{Tokens: proseTokens}, changeplan.ModelFault{Fault: p.fault, Detail: "status 200"}
	}
	return changeplan.Written{Words: p.titles, Tokens: proseTokens}, nil
}

func newBoundProse() *boundProse {
	return &boundProse{titles: `{"issues":[{"title":"Test the navigation beacon"}]}`, bounds: make(chan changeplan.Bound, 8)}
}

// settled waits until the run has left its work, waiting or ended, and answers it.
func (w commandWitness) settled(t *testing.T, path string) goingRunWithPlan {
	t.Helper()
	return testwait.Until(t, "the run to leave its work", func() (goingRunWithPlan, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		return run, run.State != "queued" && run.State != "working"
	})
}

func stopReason(run goingRunWithPlan) string {
	if run.StopReason == nil {
		return ""
	}
	return *run.StopReason
}

// endOffers is what the end frame of a run offers the person.
func endOffers(t *testing.T, w commandWitness, id string) []string {
	t.Helper()
	var raw []byte
	if err := w.db.Pool.QueryRow(t.Context(), `select data from going_run_events where run_id = $1::uuid and name = 'end'`, id).Scan(&raw); err != nil {
		t.Fatalf("read the run's end frame: %v", err)
	}
	var end struct {
		Offers []string `json:"offers"`
	}
	if err := json.Unmarshal(raw, &end); err != nil {
		t.Fatalf("read the run's end frame %s: %v", raw, err)
	}
	return end.Offers
}

// requireStoppedAtBound holds R10 for a run that a bound stopped: it is stopped, not failed, its
// reason names the bound, its end offers Continue, and it keeps the steps it saved.
func requireStoppedAtBound(t *testing.T, w commandWitness, run goingRunWithPlan, code string) {
	t.Helper()
	if reason := stopReason(run); run.State != "stopped" || !strings.HasPrefix(reason, code+": ") {
		t.Fatalf("the run is %s with %q; want it stopped at %s", run.State, reason, code)
	}
	if offers := endOffers(t, w, run.ID); !slices.Contains(offers, "continue") {
		t.Fatalf("the run stopped at %s offers %v; want Continue", code, offers)
	}
	if steps := runCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid`, run.ID); steps == 0 {
		t.Fatalf("the run stopped at %s kept no step of the work it did", code)
	}
}

func setRunCalls(t *testing.T, w commandWitness, id string, calls int) {
	t.Helper()
	seedExec(t, w.db, "the model calls an earlier period made", `update going_runs set budget_used = budget_used || jsonb_build_object('calls', $2::int)
		where id = $1::uuid`, id, calls)
}

// childrenToRaise files parents issues, each with one sub-issue, and answers the words that ask
// to raise the sub-issues and the decisions that pick them.
func (w commandWitness) childrenToRaise(t *testing.T, parents int) (words string, yes []string) {
	t.Helper()
	yes = []string{"op:priority", "children"}
	var keys []string
	for at := range parents {
		parent := w.fileIssue(t, fmt.Sprintf("Deck %d", at+1))
		child := decodeBody[struct{ Key string }](t, created(t, "file a sub-issue", createIssueRequest(t, w.alice, map[string]any{
			"project": commandWitnessProject, "title": fmt.Sprintf("Paint deck %d", at+1), "parent": parent,
		})))
		keys, yes = append(keys, parent), append(yes, child.Key)
	}
	return "set the sub-issues of " + strings.Join(keys, ", ") + " to priority 2", yes
}

// TestEachLevelBoundsTheModelCallsOfARun gives a run of each level the model calls of its level
// but two, and reads where it stops: after two more decisions, at the call budget, with Continue.
func TestEachLevelBoundsTheModelCallsOfARun(t *testing.T) {
	t.Parallel()
	for level, calls := range map[string]int{"fast": 6, "standard": 24, "deep": 80} {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			words, yes := w.childrenToRaise(t, 3)
			var made atomic.Int64
			scriptDecisions(t, w.server, &scriptedDecisions{yes: yes, seen: func([]byte) { made.Add(1) }})
			w.server.deps.ChangeWriter = scriptedTitles("")
			path := w.ask(t, goingRunInput{Words: words, Line: "do", Level: level})
			setRunCalls(t, w, runIDOf(path), calls-2)
			runPlanner(t, w.server)
			run := w.settled(t, path)
			requireStoppedAtBound(t, w, run, "CALL_BUDGET")
			if !strings.Contains(stopReason(run), fmt.Sprintf("the %d model calls a %s run may", calls, level)) {
				t.Errorf("the run says %q; want the %d calls of a %s run", stopReason(run), calls, level)
			}
			if got := made.Load(); got != 2 {
				t.Errorf("a %s run with 2 of its %d calls left made %d decisions", level, calls, got)
			}
			if used := runUsedOf(t, w, run.ID); used.Calls != calls {
				t.Errorf("the run's record holds %d calls; want %d", used.Calls, calls)
			}
		})
	}
}

// TestEachLevelBoundsTheOutputTokensAndEffortOfEachCall reads the bound of the prose call that a
// run of each level makes.
func TestEachLevelBoundsTheOutputTokensAndEffortOfEachCall(t *testing.T) {
	t.Parallel()
	for level, want := range map[string]changeplan.Bound{
		"fast": {OutputTokens: 4000, Effort: "low"}, "standard": {OutputTokens: 8000, Effort: "medium"}, "deep": {OutputTokens: 16000, Effort: "high"},
	} {
		t.Run(level, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
			prose := newBoundProse()
			w.server.deps.ChangeWriter = prose
			runPlanner(t, w.server)
			path := w.ask(t, goingRunInput{Words: "file a beacon test for " + commandWitnessProject, Line: "do", Level: level})
			if got := testwait.Receive(t, "the run's prose call", prose.bounds); got != want {
				t.Fatalf("a %s run's prose call may write %d tokens at %q effort; want %d at %q", level, got.OutputTokens, got.Effort, want.OutputTokens, want.Effort)
			}
			w.reaches(t, path, "waiting")
		})
	}
}

// TestAProseCallIsOneOfTheRunsModelCalls counts the prose call of a run among its model calls,
// and refuses it to a run that has made the calls of its level.
func TestAProseCallIsOneOfTheRunsModelCalls(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	var made, beforeProse atomic.Int64
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject},
		seen: func([]byte) { made.Add(1) }})
	prose := &countedProse{titles: `{"issues":[{"title":"Test the navigation beacon"}]}`, before: func() { beforeProse.Store(made.Load()) }}
	w.server.deps.ChangeWriter = prose
	words := "file a beacon test like " + issue + " for " + commandWitnessProject

	stop := startPausedPlanner(t, w.server)
	first := w.ask(t, goingRunInput{Words: words, Line: "do", Level: "fast"})
	w.reaches(t, first, "waiting")
	stop()
	if used := runUsedOf(t, w, runIDOf(first)); used.Calls != int(made.Load())+1 || prose.calls.Load() != 1 {
		t.Fatalf("a run of %d decisions and %d prose calls saved %d model calls; want each counted", made.Load(), prose.calls.Load(), used.Calls)
	}

	const fastCalls = 6
	second := w.ask(t, goingRunInput{Words: words, Line: "do", Level: "fast"})
	setRunCalls(t, w, runIDOf(second), fastCalls-int(beforeProse.Load()))
	made.Store(0)
	runPlanner(t, w.server)
	requireStoppedAtBound(t, w, w.settled(t, second), "CALL_BUDGET")
	if made.Load() != beforeProse.Load() || prose.calls.Load() != 1 {
		t.Fatalf("a run whose decisions spent its last calls made %d decisions and %d prose calls in all; want %d and no second prose call",
			made.Load(), prose.calls.Load(), beforeProse.Load())
	}
}

// plannerInstance is the instance of the agent that agentOf starts.
const plannerInstance = "planner"

// startPausedPlanner starts a planner of served that the answered stop ends at once, as a
// restart of its process does: the runs it held keep their leases until those end.
func startPausedPlanner(t *testing.T, served *server) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	agent, listener := served.agentOf(ctx)
	go func() {
		defer close(stopped)
		if err := agent.Run(ctx); err != nil {
			t.Errorf("the paused planner's loop ended with %v", err)
		}
		listener.stopInTest()
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the change planner to stop", stopped)
	})
	return func() {
		cancel()
		testwait.Receive(t, "the change planner to stop", stopped)
	}
}

type countedProse struct {
	titles string
	before func()
	calls  atomic.Int64
}

func (p *countedProse) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	p.before()
	p.calls.Add(1)
	return changeplan.Written{Words: p.titles, Tokens: proseTokens}, nil
}

// TestAModelCallPastItsDeadlineStopsTheRunAtThatBound: a decision call held past its 200 ms
// deadline, and a prose call whose model reports it went past its time, stop the run at
// MODEL_CALL_TIME, as R10 says of a bound: the run is stopped, not failed, keeps its steps and
// offers Continue.
func TestAModelCallPastItsDeadlineStopsTheRunAtThatBound(t *testing.T) {
	t.Parallel()
	for _, late := range []string{"a decision call", "a prose call"} {
		t.Run(late, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			decisions := &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}}
			prose := newBoundProse()
			if late == "a decision call" {
				decisions.held, decisions.left, decisions.release, decisions.holdOn = make(chan struct{}, 4), make(chan struct{}), make(chan struct{}), `"op:create"`
			} else {
				prose.fault = agentloop.FaultTime
			}
			scriptDecisions(t, w.server, decisions)
			w.server.deps.ChangeWriter = prose
			runPlanner(t, w.server, func(_ *goingagent.Agent, a *AgentListener) { a.decisionTime = 200 * time.Millisecond })
			run := w.settled(t, w.ask(t, goingRunInput{Words: "file a beacon test like " + issue + " for " + commandWitnessProject, Line: "do"}))
			requireStoppedAtBound(t, w, run, "MODEL_CALL_TIME")
			if !strings.HasSuffix(stopReason(run), goingBoundContinue) {
				t.Errorf("the run says %q; want it to say %q", stopReason(run), goingBoundContinue)
			}
		})
	}
}

// TestARunCutAtItsOutputTokensStopsAtThatBound gives a run a prose call that the model cut at its
// output tokens.
func TestARunCutAtItsOutputTokensStopsAtThatBound(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
	prose := newBoundProse()
	prose.fault = agentloop.FaultLength
	w.server.deps.ChangeWriter = prose
	runPlanner(t, w.server)
	run := w.settled(t, w.ask(t, goingRunInput{Words: "file a beacon test like " + issue + " for " + commandWitnessProject, Line: "do", Level: "fast"}))
	requireStoppedAtBound(t, w, run, "OUTPUT_TOKEN_BUDGET")
	if !strings.Contains(stopReason(run), "the 4000 tokens a call of a fast run may") {
		t.Errorf("the run says %q; want the 4000 tokens of a fast run's call", stopReason(run))
	}
}
