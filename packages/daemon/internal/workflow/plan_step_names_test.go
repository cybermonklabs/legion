package workflow

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// storedAgentNames is the name of each stored step of task in plan, in the order of its places.
func storedAgentNames(t *testing.T, plan *record.StoredPlan, task string) []claim.Agent {
	t.Helper()
	if plan == nil {
		t.Fatal("no plan is stored")
	}
	var names []claim.Agent
	for _, step := range plan.Steps[task] {
		names = append(names, step.Agent)
	}
	return names
}

// Each step a plan's write stores holds the name of its agent (record.PlanStep.Agent), which
// record.NameAgents gives where the steps are written: the project's default steps a run with no
// plan takes (defaultRows) and an owner's version (writeVersion). While no plan names a key, each
// step is named for its role. The fault: a step stored with no name, whose agent no later release
// can name, since the migration that named the rows already found has run.
func TestAStoredStepIsNamedForItsRole(t *testing.T) {
	t.Parallel()
	t.Run("the default steps of a run with no plan", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		got := storedAgentNames(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, defaultTask)
		// The default steps are todaysStoredSteps: four of them each named for its role, and the
		// owner's acceptance, whose agent is the issue's own architect, with no name.
		if want := []claim.Agent{"planner", "implementer", "tester", "reviewer", ""}; !slices.Equal(got, want) {
			t.Fatalf("the default steps of %s are stored with the names %q, want %q, each its role's and none for the owner's", root.Key, got, want)
		}
	})

	t.Run("an owner's version", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		task := givenTask(t, "Build the widget.", "implementer", "tester", "reviewer")

		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), ownersPlan(t, root.Key, root.Generation, 1, task)))

		got := storedAgentNames(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, task.ID)
		if want := []claim.Agent{"implementer", "tester", "reviewer"}; !slices.Equal(got, want) {
			t.Fatalf("the owner's version of %s is stored with the names %q, want %q, each its role's", root.Key, got, want)
		}
	})
}
