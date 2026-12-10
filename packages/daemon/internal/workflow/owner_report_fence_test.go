package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheOwnersReportIsTakenWhateverArchitectItsStepsRowNames(t *testing.T) {
	t.Parallel()
	owner := architectOf(t)
	above := subArchitect(t, "LEGION-207")
	for _, rowClaim := range []claim.Token{above, owner} {
		t.Run(string(rowClaim), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "tester:owner")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			planted, err := pool.Exec(t.Context(), "update phases set claim = $1 where issue = $2 and role = $3 and step_task = 'a' and step_place = 1",
				string(rowClaim), root.Key, string(claim.RoleImplementer))
			if err != nil {
				t.Fatal(err)
			}
			if planted.RowsAffected() != 1 {
				t.Fatalf("the fixture planted the claim on %d rows of task a's step 1, want the one row", planted.RowsAffected())
			}
			ownerReportsStep1(t, pool, engine, root.Key)
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		})
	}
}
