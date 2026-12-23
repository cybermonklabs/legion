package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A stored default step takes the type of its role among Legion's own: an engine whose
// configuration names no deployment stores the project's default steps with the types Legion's
// roles have. A role the plan defines takes the plan's type
// (TestAPlansRoleIsStoredWithItsTypeAndAChangedRoleIsAChangedTask).
func TestAStoredStepTakesTheTypeOfItsRoleInTheDeployment(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)

	firstStep(t, pool, engine, root.Key)

	if got := stepsOfTask(planStandingOf(t, pool, engine, root.Key, root.Generation).plan, plan.DefaultTask); !reflect.DeepEqual(got, todaysStoredSteps) {
		t.Fatalf("the stored default steps = %v, want Legion's own roles with theirs, %v", got, todaysStoredSteps)
	}
}
