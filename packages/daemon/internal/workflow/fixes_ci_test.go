package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A run's first step marks no task as one that takes a fix (record.PlanTask.FixesCI):
// takeFirstPlan writes the default rows with no mark, so the run's testing step and its task's end
// read every check, the ones a CI job runs among them.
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
