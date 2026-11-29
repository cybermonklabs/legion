package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner's fail of its acceptance by complete_step returns the task to the step its returnTo
// names: on `implementer tester acceptance:owner`, the owner's fail of step 3 with returnTo 2,
// applied as the fact the route makes of it (api's ownersAcceptance: a move back to the phase step
// 2 runs as, naming step 2, the run the report named, the report's summary as its reason and its
// commit), puts the task at step 2, the tester's, and the tester's task holds the owner's report.
//
// The control: a fail that returns to the step the plan reads (step 1, the implementer's) puts the
// task at step 1, and the tester is started with no task of this move.
func TestAnOwnersFailedAcceptanceReturnsTheTaskToTheStepItNames(t *testing.T) {
	t.Parallel()
	const report = "the widget renders, but its tests skip the empty case"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester", "acceptance:owner")
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))

	fail := rootsMoveBack(t, pool, engine, root.Key, plan.RunsAs("tester"), report)
	fail.ReturnTo, fail.Commit = 2, reportedCommit
	if result := applyFacts(t, pool, engine)("owner-fails", fail); result.Refusal != nil {
		t.Fatalf("the owner's fail of its acceptance was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
	if start := lastStartOf(t, pool, root.Key, claim.RoleTester); start.Phase != phase.Testing || !strings.Contains(start.Task, report) {
		t.Fatalf("the tester's start after the owner's fail = %+v, want one in testing whose task holds the owner's report %q", start, report)
	}
}
