package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A completion the workflow core takes as the pass of its task's last step lets each task that pass
// made ready start, and the core's settle, which ends the fact, starts it (its startReady, R7): a,
// one implementer's step, runs with its run open, and d, one implementer's step of its own agent
// that needs a, waits. a's implementer completes through the completion route, whose move the core
// makes: a has passed its steps, done on a run of the earlier rule and passed on a run of task
// attestation, where a passed need lets a task start (needReady). d then runs at its first step,
// its start queued under its own agent's claim, and a's run ended passed, the end the core named.
//
// The fault it catches is a fact that starts none of the tasks a core move made ready (its control:
// the core's settle with no start pass, under which d waits at no act).
func TestACoreMovePastATasksLastStepStartsTheTasksItMadeReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pool    func(*testing.T) *pgxpool.Pool
		attests bool
		passed  record.TaskState
	}{
		{name: "a run of the earlier rule", pool: migratedPool, passed: record.TaskDone},
		{name: "a run of task attestation", pool: attestationPool, attests: true, passed: record.TaskPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := tc.pool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if tc.attests {
					if err := records.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true); err != nil {
						return err
					}
				}
				// The issue's branch holds a's pull request alone, not the root's #42.
				return records.DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			if tc.attests {
				assertAttestationRun(t, pool, root.Key, root.Generation)
			}
			seedTaskPRs(t, pool, root.Key, "a")
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1, Task: "implement a"}, stepClock, true)

			implemented := completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")
			implemented.Entry = 1
			mustTake(t, "a's implementer's completion", complete(t, pool, engine, "a-implemented", implemented))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", tc.passed, stepPlace(1))
			assertTask(t, tasks, "d", record.TaskRunning, stepPlace(1))
			if got := startClaims(t, pool, root.Key, claim.RoleImplementer); !slices.Contains(got, agentClaim(t, root.Key, "implementer-2")) {
				t.Fatalf("the implementer's starts of %s name the claims %v, want one of d's agent implementer-2", root.Key, got)
			}
			writes := stepWrites(t, pool, root.Key)
			ended := slices.IndexFunc(writes, func(w record.StepRecord) bool { return w.Task == "a" && isEnd(w) })
			started := slices.IndexFunc(writes, func(w record.StepRecord) bool { return w.Task == "d" && isStart(w) })
			if ended < 0 || *writes[ended].Result != string(ResultPassed) || started < ended {
				t.Fatalf("the step records of %s = %+v, want a's run ended passed before d's step started", root.Key, writes)
			}
		})
	}
}

// The first start of an attester whose input waits at its merge's gate, read from the record (R7;
// LEGION's decision with CHECK of 2026-12-18 15:28Z, CHECK's note section 5b): a merges by itself
// and waits at its merge's gate after its implementation passed at head-a; d, one tester's step that
// needs a and so attests it, waits for its needs at no act. The fact's settle starts d through the
// core's start pass: d runs at its first step, its Pass 0, no rejoin booked.
//
// What #10082's head 3e5132c7 does with such a record (measured on the core's state, 2026-12-18): its
// settle has no start pass and reads a at its gate as no passed input, so d waits at no act until the
// engine's startReady starts it. The fault the guard catches, on this branch before it: the settle's
// first rejoin clause took d as an idle attester, Pass 1 and the rejoin's reason, with no start_task.
func TestAnAttestersFirstStartReadFromTheRecordIsAStart(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1), merges: true},
		planTask{id: "d", steps: []string{"tester"}, agents: []claim.Agent{"test-d"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a"); err != nil {
			return err
		}
		since := stepClock
		return records.SetStepWait(t.Context(), tx, f.issue.Key, 1, "a", record.StepWaitAttestation, &since)
	})
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.StepWait != record.StepWaitAttestation || a.PassedHead != "head-a" {
		t.Fatalf("a before the settle = %+v, want it waiting at its merge's gate at head-a: this case proves nothing", a)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.Counts.Pass != 0 {
		t.Fatalf("d after the settle = %+v, want it running at its first step with Pass 0: a first start is a start, not a rejoin", d)
	}
}

// An open Dispatch child holds no start the workflow core makes (R9, unboundChildrenHold): x is done,
// a needs x and waits, and a child of the issue is open. A task the core starts has a need, so its
// plan holds two tasks or more, whose starts no unbound child holds; the settle starts a, which waits
// for its join with its task_branch row queued, and the issue stands in implementing, not
// awaiting_children (CHECK's item 3 of 2026-12-18, which this case shows needs no rule).
//
// The fault it catches is a core start the guard of open children holds (its control:
// unboundChildrenHold answering true, under which the engine would hold a's first step and the issue
// would await the child).
func TestAnOpenChildHoldsNoStartTheCoreMakes(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, needs: []string{"x"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "x", "legion/"+root.Key)
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.coreEvents.Settle(ctx, tx, root.Key, "settle:"+root.Key)
	})
	if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.AwaitingChildren || issue.ChildrenWait != nil {
		t.Fatalf("%s after the settle stands in %s holding %+v, want no hold: an open child holds no start of a plan of two tasks", root.Key, issue.Phase, issue.ChildrenWait)
	}
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1), record.StepWaitJoin)
	if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"a at 1"}) {
		t.Fatalf("the task_branch rows of %s = %v, want a's one", root.Key, rows)
	}
}
