package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The silence pass tells an owner each acceptance of its that is open, whatever task the issue's
// own standing names. Task a stands at the owner's acceptance and task b implements, so the issue
// stands where b does; the owner, silent past the bound since a's acceptance started, is told a's
// acceptance.
//
// The control is the issue with b gone from the plan: a alone stands at the acceptance, which the
// pass told before this change too.
func TestTheSilencePassTellsAnOwnerEachOpenAcceptanceWhateverTheIssuesStanding(t *testing.T) {
	t.Parallel()
	for _, beside := range []bool{true, false} {
		name := "a at its acceptance beside b implementing"
		if !beside {
			name = "a at its acceptance alone"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Admitted)
			a := planTask{id: "a", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"implementer-a", ""},
				state: record.TaskRunning, place: stepPlace(2)}
			c := planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-c"}, needs: []string{"a"}, state: record.TaskWaiting}
			tasks := []planTask{a}
			if beside {
				b := planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-b", "tester-b"},
					state: record.TaskRunning, place: stepPlace(1)}
				c.needs = []string{"a", "b"}
				tasks = append(tasks, b)
			}
			seedTasks(t, pool, root.Key, root.Generation, append(tasks, c)...)
			owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, owner, record.RunEntry{}, stepClock, true)
			if beside {
				seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
					agentClaim(t, root.Key, "implementer-b"), record.RunEntry{}, stepClock, true)
			}
			seedIdleOwner(t, pool, root.Key, root.Key, time.Time{})

			applyOwned(t, pool, engineAt(stepClock.Add(time.Hour)), "owner-silent:open-step", ownerSilence(root.Key, root.Generation))
			told := ownerSteps(t, pool, root.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || told[0].OwnerStep.Task != "a" || told[0].Phase != phase.Accepting {
				t.Fatalf("the pass told %+v, want one owner-step of task a's acceptance", told)
			}
		})
	}
}
