package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	returnsSink  = "task-0"
	returnsInput = "task-1"
	returnsOwner = "task-2"
	returnsCI    = "ci"
)

type returnWalk struct {
	*attestationFixture
	apply func(string, intake.Fact) intake.Result
	seq   int64
}

func newReturnWalk(t *testing.T, tasks ...planTask) *returnWalk {
	t.Helper()
	f := newAttestationFixture(t, tasks...)
	return &returnWalk{attestationFixture: f, apply: applyFactsRaw(t, f.pool, f.engine), seq: 1000}
}

func (w *returnWalk) check(head string) {
	w.t.Helper()
	w.seq++
	id := fmt.Sprintf("check-state-%d", w.seq)
	mustTake(w.t, "CI passed at "+head, w.apply(id, intake.DispatchCheckState{
		Key: w.issue.Key, Repo: w.issue.GitHubRepo, Head: head, Mark: record.EventMark{Seq: w.seq, At: stepClock},
		Checks: []string{returnsCI}, Check: returnsCI, State: "yes", Roles: []string{"implementer", "tester", "reviewer"},
	}))
	if held, _ := heldStates(w.t, w.pool, w.issue.Key, head, id); held.States[returnsCI].State != "yes" {
		w.t.Fatalf("CI at head %s = %+v, want pass", head, held)
	}
}

func (w *returnWalk) take(task string, role claim.Role, place int) record.Run {
	w.t.Helper()
	start := deliverStart(w.t, w.pool, w.issue.Key, task, role)
	run := w.run(task, place)
	if run.Entry.Entry == 0 || run.Entry.Entry != start.Entry || run.Mark != record.RunOpen {
		w.t.Fatalf("%s step %d delivered entry %d, run = %+v; want an open run of that entry", task, place, start.Entry, run)
	}
	return run
}

func (w *returnWalk) run(task string, place int) record.Run {
	w.t.Helper()
	var run record.Run
	seedRecord(w.t, w.pool, func(tx pgx.Tx) error {
		var err error
		run, _, err = w.engine.store.LatestRun(w.t.Context(), tx, w.issue.Key, stepPlace(place).StepPlace(task))
		return err
	})
	return run
}

func (w *returnWalk) report(task string, run record.Run, head, verdict, report string, failed ...string) intake.Result {
	w.t.Helper()
	return w.apply(report, intake.HandoffComplete{
		Issue: w.issue.Key, Generation: w.issue.Generation, Task: task, Role: run.Role, Claim: run.Claim, Entry: run.Entry.Entry,
		Commit: head, Summary: report, Verdict: verdict, HandoffRecord: report, HandoffVersion: 1,
		Report: fmt.Sprintf(`{"finding":%q}`, report), FailedTasks: failed,
	})
}

func (w *returnWalk) working(task string, at phase.Phase, run record.Run) string {
	w.t.Helper()
	ctx := w.t.Context()
	st, err := testpg.OpenStore(ctx, w.pool.Config().ConnString())
	if err != nil {
		w.t.Fatal(err)
	}
	defer st.Close()
	loc, err := fake.NewRuntime().Spawn(ctx, runtime.SpawnSpec{Claim: run.Claim, Generation: w.issue.Generation})
	if err != nil {
		w.t.Fatal(err)
	}
	session := "session-" + task
	delivery := supervise.Delivery{ID: fmt.Sprintf("turn:%s:%d", task, run.Entry.Entry),
		Phase: at, PlanTask: task, Generation: w.issue.Generation, Entry: run.Entry.Entry, Task: run.Entry.Task,
		QueuedAt: stepClock, DeliveredAt: stepClock, ConfirmedAt: stepClock, Prompted: true, Ran: true}
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: run.Claim, Project: "legion", Tree: w.issue.Tree, Issue: w.issue.Key,
		Role: run.Role, Generation: w.issue.Generation, State: supervise.StateWorking, Locator: &loc, Session: session,
		GivenEntry: run.Entry.Entry, LastTurnStart: stepClock, Pending: &delivery})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := st.PutClaimAndDelivery(ctx, c, delivery); err != nil {
		w.t.Fatal(err)
	}
	return session
}

func (w *returnWalk) pass(task string, run record.Run, report string) {
	w.t.Helper()
	verdict := ""
	if run.Role == claim.RoleTester {
		verdict = "pass"
	}
	mustTake(w.t, report, w.report(task, run, w.pulls[task].HeadSHA, verdict, report))
}

func (w *returnWalk) tasks() map[string]record.PlanTask {
	w.t.Helper()
	return tasksOf(w.t, w.pool, w.engine, w.issue.Key)
}

func (w *returnWalk) onlyReturn(task string, place, returns int, reports ...string) {
	w.t.Helper()
	got := w.tasks()[task]
	starts := taskStarts(w.t, w.pool, w.issue.Key, task)
	if got.State != record.TaskRunning || got.Place != stepPlace(place) || got.Counts.Pass != returns || len(starts) != 1 {
		w.t.Fatalf("%s after the return = %s at %+v, %d returns, queued starts %v; want only step %d ready, with %d returns",
			task, got.State, got.Place, got.Counts.Pass, starts, place, returns)
	}
	for _, report := range reports {
		if !strings.Contains(starts[0].Task, report) {
			w.t.Errorf("%s step %d's return omits %q: %s", task, place, report, starts[0].Task)
		}
	}
}
