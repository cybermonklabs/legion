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

// The ready of a claim whose latest run is of a task a later version removed applies, as the
// boot's replay of a stored ready applies it (the daemon's applyTerminal, under the source and
// event id it uses). Task a runs its tester's step, and b stopped at its planner's step, which the
// planner's own claim ran and ended. Then b's rows go, as an earlier release's version that removed
// b wrote them (record.Store.DeleteTasks), so the planner's latest run names a task the plan no
// longer holds. Nobody owes that task's merge forward, so the ready asks nothing and holds nothing,
// and says so at WARN, naming the task and the claim.
//
// The fault it catches is a ready that fails on that run's task: the fact never applies, and the
// daemon exits at each boot that replays it. Its controls are askAgain refusing the task, as it
// did, and holdSentWorker refusing it with askAgain's skip in place; each fails the apply.
func TestTheReadyOfAClaimWhoseLastRunsTaskWasRemovedAsksNothing(t *testing.T) {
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

	result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", fmt.Sprintf("supervise:%s:2:ready", planner),
		intake.ClaimReady{Issue: root.Key, Role: claim.RolePlanner, Launch: 2}, engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the planner's ready of launch 2 = %+v, %v; want it applied", result.Refusal, err)
	}
	if got := mergeForwardMessages(t, pool)[before:]; len(got) != 0 {
		t.Errorf("the planner's ready queued %+v, want no merge-forward message", got)
	}
	warned := logLines(t, &logged, slog.LevelWarn, "")
	if len(warned) == 0 {
		t.Fatalf("the planner's ready logged no WARN line, want one naming task b:\n%s", logged.String())
	}
	for _, line := range warned {
		if line["task"] != "b" || line["claim"] != string(planner) {
			t.Errorf("a WARN line of the planner's ready = %+v, want it to name task b and the claim %s", line, planner)
		}
	}
}
