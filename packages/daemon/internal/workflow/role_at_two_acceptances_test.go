package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task may name one role at two steps of one key: the owner's acceptance stands at two steps of
// `implementer acceptance:owner reviewer acceptance:owner tester`. The step after a sign-off reads
// the report of the step before the acceptance the task stands at. At the second acceptance,
// step 4, that step is the reviewer at step 3, so the tester at step 5 reads the reviewer's report,
// review version 2, and no implementer report. The two sign-offs carry their own fact ids, since
// one id would deduplicate the second.
func TestASignOffAtASecondAcceptanceReadsTheStepBeforeIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer", "acceptance:owner", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reportsHandoff(t, pool, engine, root.Key, claim.RoleImplementer, 3)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 2})

	if result := signsOffAs(t, pool, engine, root.Key, "sign-off-1-"+root.Key); result.Refusal != nil {
		t.Fatalf("the first sign-off, at step 2, was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
	reportsHandoff(t, pool, engine, root.Key, claim.RoleReviewer, 2)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 4})

	if result := signsOffAs(t, pool, engine, root.Key, "sign-off-2-"+root.Key); result.Refusal != nil {
		t.Fatalf("the second sign-off, at step 4, was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, record.TaskPlace{Kind: record.PlaceStep, Position: 5})
	start := lastStartOf(t, pool, root.Key, claim.RoleTester)
	if start.Phase != phase.Testing || !strings.Contains(start.Task, "Handoff: review version 2") || strings.Contains(start.Task, "Handoff: implement") {
		t.Fatalf("the tester's start = %+v, want testing, told Handoff: review version 2 and no Handoff: implement", start)
	}
}
