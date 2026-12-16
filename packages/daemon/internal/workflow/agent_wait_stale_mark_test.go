package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A wait for an agent is the workflow core's, of the generation that opened it, so no row of a
// later generation keeps one the core does not own (INFRA-3570 S2): p's step waits for k, which s
// does, on the core's one wait its start opened (coreWait), its row keeping the wait's mark; the
// run is carried to generation 2 as a re-admission that keeps its run carries it
// (record.Store.CarryPlan, carried). The carried row of p keeps no wait, no moment, no kept start and
// no mark, while generation 1's row keeps all of them: the new generation's start of p is handed to
// the core again, which decides it on a wait of its own.
//
// The fault it catches is a carry that copies the wait and its kept start into the new generation
// (its control: CarryPlan without the update that ends a carried wait for an agent), under which p's
// row of generation 2 waits for k on a wait no obligation of the core holds: the stale mark the loader
// skips, so p waits for k forever. That row was the source of the waits the deleted adoptWaits took
// onto the core's wait; the test of that adoption it replaces seeded such a row by hand.
func TestACarriedPlanKeepsNoWaitForAnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "s"}, state: record.TaskWaiting})
	coreWait(t, pool, engine, root.Key, "p", claim.RoleImplementer)

	next := root.Generation + 1
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().CarryPlan(t.Context(), tx, root.Key, root.Generation, next, true)
	})

	mark := func(generation uint64) int64 {
		t.Helper()
		var effect int64
		if err := pool.QueryRow(t.Context(), `select agent_wait_effect from plan_tasks where issue = $1 and generation = $2 and task = 'p'`,
			root.Key, int64(generation)).Scan(&effect); err != nil {
			t.Fatalf("read p's mark of the core's wait at generation %d: %v", generation, err)
		}
		return effect
	}
	var waited, carried record.PlanTask
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for generation, task := range map[uint64]*record.PlanTask{root.Generation: &waited, next: &carried} {
			stored, err := record.NewStore().Plan(t.Context(), tx, root.Key, generation)
			if err != nil {
				return err
			}
			p, ok := stored.TaskOf("p")
			if !ok {
				t.Fatalf("the plan of %s at generation %d holds no task p", root.Key, generation)
			}
			*task = p
		}
		return nil
	})
	if waited.StepWait != record.StepWaitAgent || waited.StepWaitSince == nil || mark(root.Generation) == 0 {
		t.Fatalf("p at generation %d waits for %q since %v with mark %d, want its agent on the core's wait, marked",
			root.Generation, waited.StepWait, waited.StepWaitSince, mark(root.Generation))
	}
	if carried.State != record.TaskRunning || carried.Place != stepPlace(1) || carried.StepWait != record.StepWaitNone ||
		carried.StepWaitSince != nil || carried.WaitedStart != (record.WaitedStart{}) || mark(next) != 0 {
		t.Fatalf("p carried to generation %d is %s at %+v, waiting for %q since %v, keeping %+v with mark %d; want running at step 1 with no wait, no kept start and no mark",
			next, carried.State, carried.Place, carried.StepWait, carried.StepWaitSince, carried.WaitedStart, mark(next))
	}
}
