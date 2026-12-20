package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// issueAndWalkOf is key as the store holds it now and the walk of its run.
func issueAndWalkOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (record.Issue, Walk) {
	t.Helper()
	return issueOf(t, pool, engine, key), walkOf(t, pool, engine, key)
}

// A failed step returns to the place the move names, not to the first place of its phase: in
// `implementer checker linter critic` three steps run as step, and the critic's fail at step 4
// that names step 3 walks the task back to step 3. Whether a fail may name that step is the
// workflow core's to judge (internal/core/workflow's returnRefusal).
func TestAFailedStepReturnsToThePlaceItNames(t *testing.T) {
	t.Parallel()
	types := map[string]string{"checker": "testing", "linter": "review", "critic": "review"}
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 4, types, "implementer", "checker", "linter", "critic")

	move(t, pool, engine, root.Key, TriggerStepFailed, stepPlace(3), record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
}

// A missing place of the failed phase is an error, not the return of a step to itself. This direct
// input exercises returnOf's guard without an inconsistent seed.
func TestAFailWhereTheTaskStandsAtNoPlaceOfItsPhaseIsAnError(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}}
	w := Walk{Stored: true, Task: "a", Steps: steps, Line: record.Line(steps, true), Merges: true}
	if _, err := w.returnOf("LEGION-208", phase.Testing, TriggerTesterFailed, record.TaskPlace{}, Row{}, Snapshot{}); err == nil {
		t.Fatalf("the return of a missing testing place = no error, want an error")
	}
}

// rolesOf is the role each notice names, in order.
func rolesOf(notices []record.Notice) []claim.Role {
	roles := make([]claim.Role, len(notices))
	for i, notice := range notices {
		roles[i] = notice.Role
	}
	return roles
}
