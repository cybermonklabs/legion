package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// signOffWith applies key's owner sign_off under a fact id of its own, so a test may sign off more
// than once (the signsOff helper's id is fixed, and a second call of it is deduplicated).
func signOffWith(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), pool, "api", id, rootsSignOff(t, pool, engine, key), engine, admissionStub{})
	if err != nil {
		t.Fatalf("the sign-off %s of %s: %v", id, key, err)
	}
	return result
}

// A task may name one role at two steps of one key (G1): the owner's acceptance stands at two
// steps of `implementer acceptance:owner reviewer acceptance:owner tester`. The step after a
// sign-off reads the report the owner accepted, the step before the acceptance the task stands at.
// At the second acceptance, step 4, that step is the reviewer at step 3, not the implementer two
// steps back: acceptedRoleOn reads the accepting the task stands at (Walk.placeIn), never the
// first accepting on the line. So the tester at step 5 is told the reviewer's report, review
// version 2, and no implementer report. The first sign-off, at step 2, still accepts on the
// implementer, as in another order it always has (TestTheStepsOfAnyOrderMoveOn/a).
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

	if result := signOffWith(t, pool, engine, root.Key, "sign-off-1-"+root.Key); result.Refusal != nil {
		t.Fatalf("the first sign-off, at step 2, was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
	reportsHandoff(t, pool, engine, root.Key, claim.RoleReviewer, 2)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 4})

	if result := signOffWith(t, pool, engine, root.Key, "sign-off-2-"+root.Key); result.Refusal != nil {
		t.Fatalf("the second sign-off, at step 4, was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, record.TaskPlace{Kind: record.PlaceStep, Position: 5})
	start := lastStartOf(t, pool, root.Key, claim.RoleTester)
	if start.Phase != phase.Testing || !strings.Contains(start.Task, "Handoff: review version 2") || strings.Contains(start.Task, "Handoff: implement") {
		t.Fatalf("the tester's start = %+v, want testing, told Handoff: review version 2 and no Handoff: implement", start)
	}
}
