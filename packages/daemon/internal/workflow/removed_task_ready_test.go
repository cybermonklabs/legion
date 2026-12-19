package workflow

import (
	"bytes"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The ready and the failure of a claim whose latest run is of a task a later version removed each
// apply, as the boot's replay of a stored claim applies them (the daemon's applyTerminal, under the
// source and event id it uses). Task a runs its tester's step, and b stopped at its planner's step,
// which the planner's own claim ran and ended. Then b's rows go, as a version that removes b
// writes them (record.Store.DeleteTasks), so the planner's latest run names a task the plan no
// longer holds. Nobody owes that task's merge forward: the ready asks nothing and holds nothing,
// the failure's worker-died notice names no owed merge, and each skipped step says so in a WARN
// line naming task b and the planner's claim.
//
// The fault it catches is a fact that fails on that run's task: it never applies, and the daemon
// exits at each boot that replays it. Its controls are the errors these steps returned before:
// askAgain's, which fails the ready first, holdSentWorker's with askAgain's skip in place, which
// fails it next, and owedAskClause's, which fails the failure.
func TestAStoredReadyOrFailureOfAClaimWhoseLastRunsTaskWasRemovedApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		fact  func(key string) intake.Fact
		// warned holds a part of the message of each skipped step's WARN line.
		warned []string
		died   int
	}{
		{name: "the ready", state: "ready",
			fact:   func(key string) intake.Fact { return intake.ClaimReady{Issue: key, Role: claim.RolePlanner, Launch: 2} },
			warned: []string{"a merge forward is not asked again", "a worker is not held for a merge forward"}},
		{name: "the failure", state: "failed",
			fact: func(key string) intake.Fact {
				return intake.ClaimFailed{Issue: key, Role: claim.RolePlanner, Reason: "the launch budget ran out"}
			},
			warned: []string{"a failed claim's notice names no merge forward"}, died: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			var logged bytes.Buffer
			engine.log = slog.New(slog.NewJSONHandler(&logged, nil))
			root := stepRoot(t, pool, phase.Testing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"}, state: record.TaskStopped, place: stepPlace(1)})
			planner := wakeTokenOf(t, root.Key, claim.RolePlanner)
			seedRun(t, pool, root.Key, root.Generation, "b", 1, planner, false)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().DeleteTasks(t.Context(), tx, root.Key, root.Generation, []string{"b"})
			})
			standAsRows(t, pool, root.Key)
			before := len(mergeForwardMessages(t, pool))
			logged.Reset()

			result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", fmt.Sprintf("supervise:%s:2:%s", planner, tc.state),
				tc.fact(root.Key), engine, admissionStub{})
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply the planner's %s = %+v, %v; want it applied", tc.state, result.Refusal, err)
			}
			if got := mergeForwardMessages(t, pool)[before:]; len(got) != 0 {
				t.Errorf("the planner's %s queued %+v, want no merge-forward message", tc.state, got)
			}
			for _, part := range tc.warned {
				lines := logLines(t, &logged, slog.LevelWarn, part)
				if len(lines) != 1 || lines[0]["task"] != "b" || lines[0]["claim"] != string(planner) {
					t.Errorf("the WARN lines of the planner's %s that say %q = %+v, want one naming task b and the claim %s:\n%s",
						tc.state, part, lines, planner, logged.String())
				}
			}
			died := noticesOfKind(t, pool, root.Key, "worker-died")
			if len(died) != tc.died || (tc.died == 1 && died[0].Role != claim.RolePlanner) {
				t.Errorf("the worker-died notices after the planner's %s = %+v, want %d of the planner", tc.state, died, tc.died)
			}
		})
	}
}
