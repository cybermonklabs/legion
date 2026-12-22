package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A freed agent goes to the held start its engine decided first, after a reload: tasks a and b,
// each `implementer tester:k`, implement while m's tester step holds agent k. a's implementer
// passes, and a's move into its tester's place finds k busy, so its start is held; then b's does
// the same. The order the engine decided the two holds in is read once both are held
// (decidedHeldOrder). A new engine on the same clock then applies m's pass, which frees k: that
// fact reads the held starts from the record, and k goes to the start decided first, while the
// other still waits.
//
// Two rows: the clock runs on, so a is held before b by every clock; and the wall clock steps back
// an hour between the two holds, as an NTP step or a host move can make it.
//
// The fault it catches is a held start whose wait the record keeps from another moment than the
// one its engine decided it at, so the reload hands the agent on in another order.
func TestAFreedAgentGoesToTheHeldStartItsEngineDecidedFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		back time.Duration
	}{
		{"the clock runs on", 0},
		{"the clock steps back between the holds", time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "m", steps: []string{"tester"}, agents: []claim.Agent{"k"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-a", "k"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-b", "k"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b", "m"}, state: record.TaskWaiting})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
			})
			seedTaskPRs(t, pool, root.Key, "a", "b", "m")

			mustTake(t, "a's implementation", applyFacts(t, pool, engine)("a-implemented",
				completedBy(t, root.Key, claim.RoleImplementer, "implementer-a", "a", "")))
			if tc.back > 0 {
				tick := engine.cfg.Clock().Add(-tc.back)
				engine.cfg.Clock = func() time.Time {
					tick = tick.Add(time.Second)
					return tick
				}
			}
			mustTake(t, "b's implementation", applyFacts(t, pool, engine)("b-implemented",
				completedBy(t, root.Key, claim.RoleImplementer, "implementer-b", "b", "")))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertWaits(t, tasks, "a", stepPlace(2), record.StepWaitAgent)
			assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitAgent)
			decided := decidedHeldOrder(t, pool, engine, root.Key)
			t.Logf("decided %v; the record keeps a's wait from %v and b's from %v", decided, *tasks["a"].StepWaitSince, *tasks["b"].StepWaitSince)
			if !slices.Equal(slices.Sorted(slices.Values(decided)), []string{"a", "b"}) {
				t.Fatalf("the held starts the engine decided = %v, want a's and b's", decided)
			}

			reloaded, _ := waitEngine()
			reloaded.cfg.Clock = engine.cfg.Clock
			mustTake(t, "m's pass", applyFacts(t, pool, reloaded)("m-tested",
				completedBy(t, root.Key, claim.RoleTester, "k", "m", "pass")))

			starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
			if len(starts) != 1 {
				t.Fatalf("the tester's starts once m freed k = %+v, want one, the start decided first (%s)", starts, decided[0])
			}
			assertStartOf(t, starts[0], decided[0])
			assertWaits(t, tasksOf(t, pool, reloaded, root.Key), decided[1], stepPlace(2), record.StepWaitAgent)
		})
	}
}
