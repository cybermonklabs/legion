package workflow

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// implementingRoot is the root at its implementer's step of the plan `implementer tester`, moved
// there by its gate's opening, so the implementer's run holds the entry that move raised.
func implementingRoot(t *testing.T, engine *Engine) (*pgxpool.Pool, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	return pool, root
}

// The operator's retry of a phase worker (`legion claims retry`) is the workflow core's retry
// (INFRA-3570 S6): the entry the worker's step stands on is owed again to its worker, raising no
// entry, so the start is that entry's own re-sent (record.SuperviseRequest.ResendEntry), which the
// claim takes though it was given that entry already; with `--fresh-session` it starts the claim in
// a session of its own. The move's start has not run yet, so the retry's start takes it out
// (record.Store.EnqueueStart: one start per wait): the implementer still has one start, the
// retry's. It moves nothing.
func TestTheOperatorsRetryResendsTheEntryItsStepStandsOn(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "resumed", true: "fresh session"}[fresh], func(t *testing.T) {
			engine := returnEngine()
			pool, root := implementingRoot(t, engine)
			before := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(before) != 1 || before[0].Entry == 0 || before[0].ResendEntry {
				t.Fatalf("premise: the move into implementing started the implementer %+v, want one start of an entry, no resend", before)
			}
			entry := before[0].Entry

			result := applyFacts(t, pool, engine)("operator-retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer, FreshSession: fresh})

			if result.Refusal != nil {
				t.Fatalf("the operator's retry was refused: %+v", result.Refusal)
			}
			after := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(after) != 1 {
				t.Fatalf("the implementer's starts after the retry = %+v, want one: the retry's takes out the move's", after)
			}
			if got := after[len(after)-1]; got.Entry != entry || !got.ResendEntry || got.FreshSession != fresh {
				t.Fatalf("the retry's start = entry %d, re-sent %t, fresh %t; want entry %d re-sent, fresh %t", got.Entry, got.ResendEntry, got.FreshSession, entry, fresh)
			}
			if at := issueOf(t, pool, engine, root.Key).Phase; at != phase.Implementing {
				t.Fatalf("the retry left %s in %s, want implementing", root.Key, at)
			}
		})
	}
}

// The core refuses a retry of a role that works no step of the issue's task, and one in a
// lingering tree, each starting nothing and moving nothing.
func TestTheOperatorsRetryOfARoleThatWorksNoStepIsRefused(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool, root := implementingRoot(t, engine)
	result := applyFacts(t, pool, engine)("operator-retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleTester})
	if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("the tester's retry = %+v, want PHASE_NOT_RESTARTED: the tester works no step at implementing", result.Refusal)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
		t.Fatalf("the refused retry started the tester %+v, want nothing", starts)
	}
}

// A held issue's retry by the operator is the architect's retry of its hold (the route sends
// intake.RetryOrEscalate for a held claim, api's restartWorkedPhase): it releases the hold of a
// failure an earlier release made, and logs that release.
func TestTheOperatorsRetryOfAHeldClaimReleasesItsHold(t *testing.T) {
	t.Parallel()
	const released = "workflow: a held phase is released"
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	pool := migratedPool(t)
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	heldByFailure(t, pool, engine, root, claim.RoleImplementer, "")
	if at := storedIssue(t, pool, root).Phase; at != phase.Held {
		t.Fatalf("premise: the stored failure holds %s in %s, want held", root, at)
	}

	result := applyFacts(t, pool, engine)("operator-retry", intake.RetryOrEscalate{Issue: root, Decision: intake.RetryDecision})

	if result.Refusal != nil {
		t.Fatalf("the retry of the held claim was refused: %+v", result.Refusal)
	}
	if at := storedIssue(t, pool, root).Phase; at != phase.Implementing {
		t.Fatalf("the retry left %s in %s, want implementing restored", root, at)
	}
	if line := logged.String(); !strings.Contains(line, released) {
		t.Errorf("the log of the retry = %q, want %q", line, released)
	}
}

// The operator's retry of a role whose step no task runs, but a stopped task stands at, is the
// architect's retry of that task's hold (the route sends intake.RetryOrEscalate naming the task,
// api's restartWorkedPhase), refused as a retry of a stopped task is (planHoldRefusal): 409
// TASK_STOPPED naming the task, nothing started and the issue where it stood. Each row stops task
// b, `implementer reviewer`, at its review. In the row of two tasks, task a runs at its
// implementer's step, so the issue stands in implementing; in the twin b is the plan's one task,
// and the issue is held from reviewing for it.
func TestTheOperatorsRetryOfAStoppedTasksRoleIsRefusedAsItsStop(t *testing.T) {
	t.Parallel()
	const stopped = "task b of LEGION-208 was stopped by its owner"
	b := planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"},
		state: record.TaskRunning, place: stepPlace(2)}
	for _, tc := range []struct {
		name  string
		tasks []planTask
		// at and hold are where the issue stands with b stopped.
		at   phase.Phase
		hold *record.Hold
	}{
		{"task a runs at its implementer's step", []planTask{
			{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
			b}, phase.Implementing, nil},
		{"the twin: b is the plan's one task", []planTask{b}, phase.Held, &record.Hold{From: phase.Reviewing, Reason: record.HoldTaskStopped}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				return records.StopTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"), stopped)
			})
			standAsRows(t, pool, root.Key)
			if issue := storedIssue(t, pool, root.Key); issue.Phase != tc.at || (issue.Hold == nil) != (tc.hold == nil) ||
				tc.hold != nil && (issue.Hold.From != tc.hold.From || issue.Hold.Reason != tc.hold.Reason) {
				t.Fatalf("premise: %s with b stopped stands in %s with hold %+v, want %s with hold %+v", root.Key, issue.Phase, issue.Hold, tc.at, tc.hold)
			}

			result := applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "b"})

			if result.Refusal == nil || result.Refusal.Code != "TASK_STOPPED" || !strings.HasPrefix(result.Refusal.Message, stopped) {
				t.Fatalf("the reviewer's retry = %+v, want TASK_STOPPED naming task b's stop", result.Refusal)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != tc.at || len(roleStartsOf(t, pool, root.Key, claim.RoleReviewer)) != 0 {
				t.Fatalf("the refused retry left %s in %s with the reviewer's starts %+v, want %s and nothing started",
					root.Key, issue.Phase, roleStartsOf(t, pool, root.Key, claim.RoleReviewer), tc.at)
			}
		})
	}
}
