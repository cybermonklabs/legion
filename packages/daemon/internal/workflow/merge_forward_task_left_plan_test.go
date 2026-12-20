package workflow

// A claim whose run names a task the plan no longer holds - a later version removed the task
// (record.Store.DeleteTasks) after the claim ran it - is a worker of no task of the plan, and every
// reader of the merge forward owed to or holding its role reads that task on the plan: the ask sent
// again at a launch's ready (askAgain), the hold of the sent worker (holdSentWorker) and the clause
// of a failure's notice (owedAskClause). Each tells, and asks and holds nothing, rather than fail
// the fact: the daemon's boot replays a claim's ready and failure (replayTerminal) through this
// same apply, and a fact that fails there ends the boot, at every start, as it ended INFRA's
// daemon on 2026-12-19 (INFRA-8856's planner, whose last run named the removed task servers).

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// taskLeftPlan seeds the root at step at generation 1 whose plan held task a, `implementer
// checker`, running at its checker's step, and task gone, `implementer`, waiting, which impl-gone
// ran, and then removed task gone, as a later version of the plan does. It answers the engine the
// test drives and impl-gone's claim.
func taskLeftPlan(t *testing.T, pool *pgxpool.Pool) (*Engine, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Step)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"impl-a", "check-a"}, state: record.TaskWaiting},
		planTask{id: "gone", steps: []string{"implementer"}, agents: []claim.Agent{"impl-gone"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), stepPlace(2), record.TaskRunning)
	})
	gone := agentClaim(t, root.Key, "impl-gone")
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "impl-a"), record.RunEntry{Entry: 1}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "check-a"), record.RunEntry{Entry: 1}, stepClock, true)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "gone", Kind: record.PlaceStep, Place: 1},
		gone, record.RunEntry{Entry: 2}, stepClock.Add(1), false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().DeleteTasks(t.Context(), tx, root.Key, root.Generation, []string{"gone"})
	})
	standAsRows(t, pool, root.Key)
	return withDeployment(returnEngine()), gone
}

// The ready of a launch of impl-gone applies, asks and holds nothing, and tells the architect of
// task gone in a notice of each reader; the failure of impl-gone's claim applies and its notice
// names task gone.
//
// The control is askAgain and holdSentWorker returning their old errors where scopeOrNoPlan finds
// no task, and owedAskClause its own: the ready then fails with "ask the merge forward of
// LEGION-208's task gone again: its plan holds no such task", and the failure with "read the merge
// owed by task gone of LEGION-208: the plan holds no such task".
func TestAClaimWhoseRunNamesARemovedTaskAppliesItsReadyAndItsFailure(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, gone := taskLeftPlan(t, pool)

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: gone, Launch: 2})
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Errorf("the ready of impl-gone sent %+v, want no merge-forward message", got)
	}
	told := noticesOf(t, pool, "LEGION-208", "checks-red")
	if len(told) != 2 {
		t.Fatalf("the ready of impl-gone told %+v, want two checks-red notices, the ask's and the hold's", told)
	}
	for _, notice := range told {
		if !strings.Contains(notice.Reason, "task gone of LEGION-208") || !strings.Contains(notice.Reason, string(gone)) {
			t.Errorf("the notice %+v names no task gone of LEGION-208 and claim %s", notice, gone)
		}
	}

	applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: gone, Reason: "the process exited"})
	died := noticesOf(t, pool, "LEGION-208", "worker-died")
	if len(died) != 1 || !strings.Contains(died[0].Reason, "task gone") {
		t.Errorf("the failure of impl-gone told %+v, want one worker-died notice that names task gone", died)
	}
}
