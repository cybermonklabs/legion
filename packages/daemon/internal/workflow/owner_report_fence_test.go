package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheOwnersReportIsTakenWhateverArchitectItsStepsRowNames(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))
	above := claim.Token(treeRoleToken(t, "LEGION-207", claim.RoleArchitect))
	for _, rowClaim := range []claim.Token{above, owner} {
		t.Run(string(rowClaim), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "tester:owner")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if _, err := pool.Exec(t.Context(), "update phases set claim = $1 where issue = $2 and role = $3", string(rowClaim), root.Key, string(claim.RoleImplementer)); err != nil {
				t.Fatal(err)
			}
			var planted, task string
			if err := pool.QueryRow(t.Context(), "select claim, step_task from phases where issue=$1 and role=$2 and step_task='a' and step_place=1", root.Key, string(claim.RoleImplementer)).Scan(&planted, &task); err != nil {
				t.Fatal(err)
			}
			if planted != string(rowClaim) || task != "a" {
				t.Fatalf("fixture did not plant the historical row: %s, %s", planted, task)
			}
			report := ownerReportAt(t, pool, engine, root.Key, owner, claim.RoleImplementer, 1, "implement-LEGION-208")
			mustTake(t, "own report despite the stale phase-row claim", applyFacts(t, pool, engine)("step-1", report))
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		})
	}
}
