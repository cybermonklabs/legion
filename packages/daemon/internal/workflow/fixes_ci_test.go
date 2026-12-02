package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A run whose first step starts before the mark is turned on takes no flag on its task
// (record.PlanTask.FixesCI): takeFirstPlan writes the default rows with no mark, so the run's
// testing step and its task's end behave as main's do. The change that turns the mark on holds
// the opposite for a run that starts once it is on.
func TestARunThatStartsBeforeTheMarkIsOnTakesNoFlag(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)

	firstStep(t, pool, engine, root.Key)

	if task := taskOf(t, pool, engine, root.Key); task.Task != plan.DefaultTask || task.FixesCI {
		t.Fatalf("the task after the first step = %+v, want default with fixes_ci false", task)
	}
}
