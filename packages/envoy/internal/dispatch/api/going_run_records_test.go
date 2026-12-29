package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

// decisionTokens is what the decision stand-in of these tests reports one call spent.
const decisionIn, decisionOut = 11, 5
const decisionTokens = decisionIn + decisionOut

// pacedProse stands in for the command-bar text model. It counts its calls, says what each one
// spent, and reports a wait for the model pacer that no test has to sit through. A call panics
// while fault is set, as a model client that dies mid-call does.
type pacedProse struct {
	titles string
	paced  time.Duration
	fault  atomic.Bool
	calls  atomic.Int64
}

func (p *pacedProse) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	if p.fault.CompareAndSwap(true, false) {
		panic("a planted fault in a prose call")
	}
	p.calls.Add(1)
	return changeplan.Written{Words: p.titles, Tokens: proseTokens, Paced: p.paced}, nil
}

// runUsed is going_runs.budget_used, what the page is served as the run's `used`.
type runUsed struct {
	Calls     int   `json:"calls"`
	WorkingMS int64 `json:"working_ms"`
	Tokens    int   `json:"tokens"`
	ModelMS   int64 `json:"model_ms"`
	PaceMS    int64 `json:"pace_ms"`
	ToolMS    int64 `json:"tool_ms"`
	QueuedMS  int64 `json:"queued_ms"`
}

func runUsedOf(t *testing.T, w commandWitness, id string) runUsed {
	t.Helper()
	var raw []byte
	if err := w.db.Pool.QueryRow(t.Context(), `select budget_used from going_runs where id = $1::uuid`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var used runUsed
	if err := json.Unmarshal(raw, &used); err != nil {
		t.Fatalf("read the run's budget_used %s: %v", raw, err)
	}
	return used
}

// TestEachPeriodOfARunSavesWhatItSpent reads going_runs.budget_used after each period of work:
// the period that planned and parked the run for its person, the period that carried the
// approved plan out, and the period of a run that failed.
func TestEachPeriodOfARunSavesWhatItSpent(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	var decisions atomic.Int64
	prose := &pacedProse{titles: `{"issues":[{"title":"Test the navigation beacon"}]}`, paced: 20 * time.Millisecond}
	scriptDecisions(t, w.server, &scriptedDecisions{
		yes:   []string{"op:create"},
		picks: map[string]string{"project:$0": commandWitnessProject},
		in:    decisionIn, out: decisionOut,
		seen: func([]byte) { decisions.Add(1) },
	})
	w.server.deps.ChangeWriter = prose
	runPlanner(t, w.server)

	path := w.ask(t, goingRunInput{Words: "file a beacon test for " + commandWitnessProject, Line: "do"})
	id := runIDOf(path)
	parked := w.reaches(t, path, "waiting")

	// The period that made the plan is saved where the run waits, before anyone approves it.
	planning := runUsedOf(t, w, id)
	if planning.WorkingMS <= 0 || planning.Calls <= 0 {
		t.Fatalf("the period that planned and parked the run saved %+v; want the working time and calls it spent", planning)
	}
	if planning.ModelMS <= 0 || planning.ToolMS <= 0 || planning.PaceMS <= 0 {
		t.Fatalf("the period saved %+v; want its model time, its pacer wait and its tool time", planning)
	}
	if want := int(decisions.Load())*decisionTokens + int(prose.calls.Load())*proseTokens; planning.Tokens != want {
		t.Fatalf("the parked run counted %d tokens; want %d: %d decisions of %d and %d prose calls of %d",
			planning.Tokens, want, decisions.Load(), decisionTokens, prose.calls.Load(), proseTokens)
	}
	if parked.Used.WorkingMS != planning.WorkingMS || parked.Used.Tokens != planning.Tokens || parked.Used.ModelMS != planning.ModelMS {
		t.Fatalf("the page is served %+v, and the run's record holds %+v", parked.Used, planning)
	}

	// The period that carries out the approved plan adds its own time to the same record.
	w.approve(t, path)
	w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
	whole := runUsedOf(t, w, id)
	switch {
	case whole.WorkingMS <= planning.WorkingMS:
		t.Fatalf("the run that carried out its plan saved %d ms of work; its planning period alone was %d", whole.WorkingMS, planning.WorkingMS)
	case whole.ToolMS <= planning.ToolMS:
		t.Fatalf("the period that wrote the approved change added no tool time: %+v, after %+v", whole, planning)
	case whole.Tokens != planning.Tokens:
		t.Fatalf("carrying out the plan spent %d tokens; a period that calls no model spends none", whole.Tokens-planning.Tokens)
	}

	// A run that fails saves its period too.
	first := decisions.Load()
	prose.fault.Store(true)
	failing := w.ask(t, goingRunInput{Words: "file a second beacon test for " + commandWitnessProject, Line: "do"})
	w.reaches(t, failing, "failed")
	failed := runUsedOf(t, w, runIDOf(failing))
	if failed.WorkingMS <= 0 || failed.ModelMS <= 0 || failed.ToolMS <= 0 {
		t.Fatalf("the period of a run that failed saved %+v; want its working, model and tool time", failed)
	}
	if want := int(decisions.Load()-first) * decisionTokens; failed.Tokens != want {
		t.Fatalf("the failed run counted %d tokens; want %d, the %d decisions it made before the fault",
			failed.Tokens, want, decisions.Load()-first)
	}
}

// TestAFastRunPlansPastTheTimeAFastRunOnceHad gives a fast run an earlier period longer than the
// 90 s a fast run's whole working time once was, and plans it in a second period. A run's model
// calls are bounded by its level; its working time is not.
func TestAFastRunPlansPastTheTimeAFastRunOnceHad(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:status"},
		picks: map[string]string{"status:" + issue: "done"}})
	w.server.deps.ChangeWriter = scriptedTitles("")

	path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do", Level: "fast"})
	id := runIDOf(path)
	seedExec(t, w.db, "an earlier period that worked longer than a fast run's old whole budget",
		`update going_runs set budget_used = budget_used || jsonb_build_object('working_ms', 120000, 'calls', 1)
		where id = $1::uuid`, id)
	runPlanner(t, w.server)

	run := testwait.Until(t, "the fast run to leave the queue", func() (goingRunWithPlan, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		return run, run.State != "queued" && run.State != "working"
	})
	if run.State != "waiting" || run.Plan == nil {
		stopped := ""
		if run.StopReason != nil {
			stopped = *run.StopReason
		}
		t.Fatalf("a fast run whose earlier period worked 120 s is %s (%s) in its second period; want waiting with a plan", run.State, stopped)
	}
	if used := runUsedOf(t, w, id); used.WorkingMS <= 120000 || used.Calls <= 1 {
		t.Fatalf("the second period added %+v to the first; want its own time and calls", used)
	}
}
