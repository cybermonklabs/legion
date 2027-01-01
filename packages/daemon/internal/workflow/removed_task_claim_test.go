package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
	return returnEngine(), gone
}

func TestAClaimWhoseRunNamesARemovedTaskAppliesItsReadyAndItsFailure(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, gone := taskLeftPlan(t, pool)

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: gone, Launch: 2})

	applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: gone, Reason: "the process exited"})
	if died := noticesOf(t, pool, "LEGION-208", "worker-died"); len(died) != 0 {
		t.Errorf("the failure of impl-gone, which works no task any more, told %+v, want no notice", died)
	}
}
