package workflow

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

func taskLeftPlan(t *testing.T, pool *pgxpool.Pool) (*Engine, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Step)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"impl-a", "check-a"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "gone", steps: []string{"implementer"}, agents: []claim.Agent{"impl-gone"}, state: record.TaskRunning, place: stepPlace(1)})
	gone := agentClaim(t, root.Key, "impl-gone")
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "impl-a"), record.RunEntry{Entry: 1}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "check-a"), record.RunEntry{Entry: 1}, stepClock, true)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "gone", Kind: record.PlaceStep, Place: 1},
		gone, record.RunEntry{Entry: 2}, stepClock.Add(1), false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		goneID := storedTaskID(t, tx, records, root.Key, root.Generation, "gone")
		if err := records.StopTask(ctx, tx, goneID, "the owner stopped it"); err != nil {
			return err
		}
		return records.DeleteTasks(ctx, tx, root.Key, root.Generation, []string{"gone"})
	})
	standAsRows(t, pool, root.Key)
	return returnEngine(), gone
}

func TestAClaimWhoseRunNamesARemovedTaskAppliesItsReadyAndItsFailure(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, gone := taskLeftPlan(t, pool)

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: gone, Launch: 2})
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Errorf("the ready of impl-gone sent %+v, want no merge-forward message", got)
	}
	if told := noticesOf(t, pool, "LEGION-208", "checks-red"); len(told) != 0 {
		t.Errorf("the ready of impl-gone told %+v, want no checks-red notice: nobody owes the removed task's merge forward", told)
	}

	applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: gone, Reason: "the process exited"})
	died := noticesOf(t, pool, "LEGION-208", "worker-died")
	if len(died) != 1 || strings.Contains(died[0].Reason, "task gone") {
		t.Errorf("the failure of impl-gone told %+v, want one worker-died notice that names no merge of task gone", died)
	}
}
