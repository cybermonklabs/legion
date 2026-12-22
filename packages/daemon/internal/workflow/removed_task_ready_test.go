package workflow

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The ready and the failure of a claim whose latest run is of a task a later version removed each
// apply, as the boot's replay of a stored claim applies them (the daemon's applyTerminal, under the
// source and event id it uses), the shape that stopped INFRA's daemon on 2026-12-19 (INFRA-8856's
// planner and its removed task servers; cybermonklabs/legion#10487 tested it first). Task a runs
// its tester's step, and b waits with a run of its planner's step on record, which the planner's
// own claim ran and ended: the shape a task stopped by a release before tasks stopped no more is
// left in (store migration 20261222085100 turns a stopped task with no running step back to
// waiting). Then b's rows go, as a version that removes b writes them (record.Store.DeleteTasks), so
// the planner's latest run names a task the plan no longer holds. A version that removes a task
// also closes its pull request and deletes its row (closeRemovedPullRequests), so nobody owes that
// task's merge forward: the ready asks and holds nothing and tells nobody, the failure's
// worker-died notice names no owed merge, and each skipped step writes one WARN line through the
// engine's logger naming task b and the planner's claim.
//
// The fault it catches is a fact that fails on that run's task: it never applies, and the daemon
// exits at each boot that replays it. Its controls are askAgain's old error, which fails the ready,
// and owedAskClause's, which fails the failure; the notices' control is askAgain and
// holdSentWorker telling the architect, which #10897 did; the logger's control is the line written
// through slog's default logger, which leaves the buffer empty.
func TestAStoredReadyOrFailureOfAClaimWhoseLastRunsTaskWasRemovedApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
		fact  func(key string) intake.Fact
		// did holds the did of each skipped step's WARN line, in order.
		did  []string
		died int
	}{
		{name: "the ready", state: "ready",
			fact: func(key string) intake.Fact { return intake.ClaimReady{Issue: key, Role: claim.RolePlanner, Launch: 2} },
			did:  []string{"asked no merge forward again", "held no worker for a merge forward"}},
		{name: "the failure", state: "failed",
			fact: func(key string) intake.Fact {
				return intake.ClaimFailed{Issue: key, Role: claim.RolePlanner, Reason: "the launch budget ran out"}
			},
			did: []string{"named no merge owed"}, died: 1},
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
				planTask{id: "b", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"}, state: record.TaskWaiting})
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
			var did []string
			if logged.Len() > 0 {
				for _, line := range logLines(t, &logged, slog.LevelWarn, "a claim's run names a task its plan no longer holds") {
					if line["task"] != "b" || line["claim"] != string(planner) {
						t.Errorf("the WARN line %+v names no task b and claim %s", line, planner)
					}
					did = append(did, fmt.Sprint(line["did"]))
				}
			}
			if strings.Join(did, "; ") != strings.Join(tc.did, "; ") {
				t.Errorf("the WARN lines of the planner's %s say %q, want %q:\n%s", tc.state, did, tc.did, logged.String())
			}
			if told := noticesOfKind(t, pool, root.Key, "checks-red"); len(told) != 0 {
				t.Errorf("the planner's %s told %+v, want no checks-red notice: nobody owes the removed task's merge forward", tc.state, told)
			}
			died := noticesOfKind(t, pool, root.Key, "worker-died")
			if len(died) != tc.died || (tc.died == 1 && (died[0].Role != claim.RolePlanner || strings.Contains(died[0].Reason, "task b"))) {
				t.Errorf("the worker-died notices after the planner's %s = %+v, want %d of the planner that names no merge of task b", tc.state, died, tc.died)
			}
		})
	}
}
