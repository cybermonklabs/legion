package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A run whose first step starts in this release takes a fix on each of its tasks
// (record.PlanTask.FixesCI), whatever plan the first step takes: the default rows it writes, an
// owner's plan given at generation 0 and carried from its start, and an owner's plan given at the
// run's own generation, which it keeps. Each plan reads false before the first step, as a plan
// the release before stored does, so the flag is the first step's. Its red is the first step's
// mark left out of takeFirstPlan: the carried plan's task then reads false after the first step.
func TestARunThatStartsUnderThisReleaseTakesTheFlag(t *testing.T) {
	t.Parallel()
	t.Run("the default rows", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		if task := taskOf(t, pool, engine, root.Key); task.Task != plan.DefaultTask || !task.FixesCI {
			t.Fatalf("the task after the first step = %+v, want default with fixes_ci true", task)
		}
	})

	t.Run("an owner's plan given at generation 0 and carried from its start", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 1),
			ownersPlan(t, "LEGION-209", 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		if waiting := planStandingOf(t, pool, engine, "LEGION-209", 0).task(t); waiting.FixesCI {
			t.Fatalf("the plan waiting at generation 0 = %+v, want fixes_ci false before any first step", waiting)
		}
		recordedAt(t, pool, "LEGION-209", "LEGION-208")

		firstStep(t, pool, engine, "LEGION-209")

		if task := taskOf(t, pool, engine, "LEGION-209"); task.Task != "a" || !task.FixesCI {
			t.Fatalf("the carried task after the first step = %+v, want a with fixes_ci true", task)
		}
	})

	t.Run("an owner's plan given at the run's own generation", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		if given := taskOf(t, pool, engine, root.Key); given.FixesCI {
			t.Fatalf("the plan given before the first step = %+v, want fixes_ci false", given)
		}

		firstStep(t, pool, engine, root.Key)

		if task := taskOf(t, pool, engine, root.Key); task.Task != "a" || !task.FixesCI {
			t.Fatalf("the kept task after the first step = %+v, want a with fixes_ci true", task)
		}
	})
}

// A task that a later version adds takes the flag of its run (record.Store.RunFixesCI), read
// before the version removes any task. This release runs one task for each issue, so a version
// adds a task where it replaces the stopped one. A run whose first step started before the
// release reads false on every task, as the upgrade wrote them, and the task its later version
// adds reads false too. The twin: a run of this release, its task marked at its first step
// (takeFirstPlan), gives the task the version adds the flag. The twin's red is that mark left out
// of takeFirstPlan: its running task then reads false.
func TestARunningRunOfTheReleaseBeforeKeepsNoFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// releaseBefore writes the run's tasks false after its first step, as the upgrade wrote
		// a run the release before started; the twin keeps what its first step wrote.
		releaseBefore bool
	}{
		{"a run of the release before", true},
		{"the twin: a run of this release", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			apply := applyFacts(t, pool, engine)
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			want := !tc.releaseBefore
			firstStep(t, pool, engine, key)
			if tc.releaseBefore {
				if _, err := pool.Exec(t.Context(), `update plan_tasks set fixes_ci = false where issue = $1 and generation = $2`, key, int64(gen)); err != nil {
					t.Fatalf("write the run as the upgrade found it: %v", err)
				}
			}
			if running := taskOf(t, pool, engine, key); running.FixesCI != want {
				t.Fatalf("the running task default = %+v, want fixes_ci %t", running, want)
			}
			if result := apply("stop", ownersStop(t, root, plan.DefaultTask)); result.Refusal != nil {
				t.Fatalf("the owner's stop of default was refused: %+v", result.Refusal)
			}

			mustTake(t, "version 1, which replaces default by a", apply(planID(key, gen, 1),
				ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

			if task := taskOf(t, pool, engine, key); task.Task != "a" || task.FixesCI != want {
				t.Fatalf("the task version 1 added = %+v, want a with fixes_ci %t, its run's", task, want)
			}
		})
	}
}
