package record

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A carried orphan's run goes on in the tree it roots: the carry of its open runs moves the run of
// each task the carried plan holds running at the run's place to the new generation, keeping its
// count of starts and the record its start wrote. A run at a place the carried task does not stand
// at stays at the generation it began in, for the core's end rule to end.
func TestACarryOfOpenRunsMovesTheRunOfEachTaskItCarriesAtItsPlace(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	const key = "LEGION-811"
	issue := issueFixture(key)
	issue.Phase, issue.Generation = phase.Testing, 1
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Testing)
		open, err := records.OpenRuns(ctx, tx, []string{key})
		must(t, err)
		for _, run := range open {
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
			must(t, err)
		}
		task := taskOf(t, tx, key, 1, plan.DefaultTask)
		if task.State != TaskRunning || task.Place.Kind != PlaceStep || task.Place.Position < 2 {
			t.Fatalf("task %s stands %s at %+v, want it running at a step past the first: the case's premise", task.Task, task.State, task.Place)
		}
		tester, err := claim.NewToken("legion", key, claim.RoleTester)
		must(t, err)
		implementer, err := claim.NewToken("legion", key, claim.RoleImplementer)
		must(t, err)
		stands, err := records.StartRun(ctx, tx, task.ID, task.Place, runStart(task.Place.StepPlace(plan.DefaultTask), tester, planGivenAt))
		must(t, err)
		behind := TaskPlace{Kind: PlaceStep, Position: 1}
		left, err := records.StartRun(ctx, tx, task.ID, behind, runStart(behind.StepPlace(plan.DefaultTask), implementer, planGivenAt))
		must(t, err)
		must(t, records.CarryPlan(ctx, tx, key, 1, 2, true))
		must(t, records.CarryOpenRuns(ctx, tx, key, 1, 2))
		after, err := records.OpenRuns(ctx, tx, []string{key})
		must(t, err)
		got := map[string]Run{}
		for _, run := range after {
			got[fmt.Sprintf("%s/%d", run.Ref.Kind(), run.Ref.Position())] = run
		}
		carried, ok := got[fmt.Sprintf("%s/%d", task.Place.Kind, task.Place.Position)]
		if !ok || carried.Ref.Generation() != 2 || carried.Ref.Starts() != stands.Ref.Starts() || carried.Claim != tester ||
			carried.Kept.ID != stands.Kept.ID || carried.Kept.Generation != 1 {
			t.Errorf("the run at the carried task's place = %+v (found %t), want the run of starts %d carried to generation 2, keeping the record %q of generation 1",
				carried, ok, stands.Ref.Starts(), stands.Kept.ID)
		}
		stayed, ok := got[fmt.Sprintf("%s/%d", behind.Kind, behind.Position)]
		if !ok || stayed.Ref.Generation() != 1 || stayed.Ref.Starts() != left.Ref.Starts() {
			t.Errorf("the run at the place behind the task = %+v (found %t), want it left at generation 1", stayed, ok)
		}
		if len(after) != 2 {
			t.Errorf("open runs after the carry = %d, want the two it found", len(after))
		}
	})
}
