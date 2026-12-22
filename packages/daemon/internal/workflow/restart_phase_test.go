package workflow

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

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

const (
	retryReleaseLog = "workflow: a held phase is released"
	retryRestartLog = "workflow: a phase its issue stands in is restarted"
)

// The operator's retry of a phase worker (`legion claims retry`) resends the step's existing entry
// to the same claim, even if the claim already received it (record.SuperviseRequest.ResendEntry).
// With `--fresh-session`, the retry starts the claim in a new session. The retry replaces the
// pending start from the move (record.Store.EnqueueStart), leaving one start and no phase change.
func TestTheOperatorsRetryResendsTheEntryItsStepStandsOn(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "resumed", true: "fresh session"}[fresh], func(t *testing.T) {
			engine := returnEngine()
			var logged bytes.Buffer
			engine.log = slog.New(slog.NewTextHandler(&logged, nil))
			pool, root := implementingRoot(t, engine)
			before := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(before) != 1 || before[0].Entry == 0 || before[0].ResendEntry {
				t.Fatalf("premise: the move into implementing started the implementer %+v, want one start of an entry, no resend", before)
			}
			entry := before[0].Entry

			logged.Reset()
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
			if got := after[0]; got.Phase != phase.Implementing || !strings.Contains(got.Task, operatorRetryReason) {
				t.Fatalf("the retry started %s on %q, want implementing with the operator's reason", got.Phase, got.Task)
			}
			// The core re-sends the entry; it does not run the legacy hold-release path.
			if line := logged.String(); strings.Contains(line, retryReleaseLog) {
				t.Errorf("the retry of an unheld step logged a hold release: %q", line)
			}
			if at := issueOf(t, pool, engine, root.Key).Phase; at != phase.Implementing {
				t.Fatalf("the retry left %s in %s, want implementing", root.Key, at)
			}
		})
	}
}

// The core refuses to retry a role that works no step where the task stands.
func TestTheOperatorsRetryOfARoleThatWorksNoStepIsRefused(t *testing.T) {
	t.Parallel()
	engine := returnEngine()
	pool, root := implementingRoot(t, engine)
	result := applyFacts(t, pool, engine)("operator-retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleTester})
	if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("the tester's retry = %+v, want PHASE_NOT_RESTARTED: the tester works no step at implementing", result.Refusal)
	}
	if at, starts := storedIssue(t, pool, root.Key).Phase, roleStartsOf(t, pool, root.Key, claim.RoleTester); at != phase.Implementing || len(starts) != 0 {
		t.Fatalf("the refused retry left %s with the tester's starts %+v, want implementing and no tester start", at, starts)
	}
}

func TestTheOperatorsRetryDoesNotStartAdmittedClosedOrLingeringIssues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		role    claim.Role
		lingers bool
		code    string
	}{
		{"admitted before any worker step", phase.Admitted, claim.RolePlanner, false, "PHASE_NOT_RESTARTED"},
		{"closed", phase.Done, claim.RoleImplementer, false, "PHASE_NOT_RESTARTED"},
		{"in a lingering tree", phase.Implementing, claim.RoleImplementer, true, "TREE_LINGERING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
			if tc.lingers {
				until := engine.now().Add(time.Hour)
				root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
			}
			seedAt(t, pool, root, root.Phase)
			child := record.Issue{Key: "LEGION-209", Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
				Tree: root.Key, Parent: record.ParentOf(root.Key), Project: root.Project, Title: "child",
				Phase: tc.at, Generation: 1, Status: PhaseStatus(tc.at), Rank: "V"}
			if child.Status == "" {
				child.Status = "todo"
			}
			seedAt(t, pool, child, tc.at)

			result := applyFacts(t, pool, engine)("operator-retry", intake.RestartPhase{Issue: child.Key, Role: tc.role})
			if result.Refusal == nil || result.Refusal.Code != tc.code {
				t.Fatalf("the retry answered %+v, want %s", result.Refusal, tc.code)
			}
			if at, starts := storedIssue(t, pool, child.Key).Phase, superviseRowsOf(t, pool, child.Key, "start"); at != tc.at || len(starts) != 0 {
				t.Fatalf("the refused retry left the child in %s with %+v queued, want %s and no start", at, starts, tc.at)
			}
		})
	}
}

// The operator's retry of a held claim uses the same path as the architect's retry
// (restartWorkedPhase sends intake.RetryOrEscalate). It releases the stored failed-claim hold
// and logs the release.
func TestTheOperatorsRetryOfAHeldClaimReleasesItsHold(t *testing.T) {
	t.Parallel()
	const reason = "retry held phase"
	for _, tc := range []struct {
		at   phase.Phase
		role claim.Role
	}{
		{phase.Implementing, claim.RoleImplementer},
		{phase.Testing, claim.RoleTester},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			var logged bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
			pool := migratedPool(t)
			const root = "LEGION-208"
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: "LEGION", Title: "root", Phase: tc.at, Generation: 1, Status: PhaseStatus(tc.at), Rank: "U"}, tc.at)
			heldByFailure(t, pool, engine, root, tc.role, "")
			if issue := storedIssue(t, pool, root); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != tc.at {
				t.Fatalf("premise: %s is in %s with hold %+v, want held from %s", root, issue.Phase, issue.Hold, tc.at)
			}
			logged.Reset()

			result := applyFacts(t, pool, engine)("operator-retry", intake.RetryOrEscalate{Issue: root, Decision: intake.RetryDecision})

			if result.Refusal != nil {
				t.Fatalf("the retry of the held claim was refused: %+v", result.Refusal)
			}
			if issue := storedIssue(t, pool, root); issue.Phase != tc.at || issue.Hold != nil {
				t.Fatalf("the retry left %s in %s with hold %+v, want %s with no hold", root, issue.Phase, issue.Hold, tc.at)
			}
			if starts := superviseRowsOf(t, pool, root, "start"); len(starts) != 1 || starts[0].Role != tc.role ||
				starts[0].Phase != tc.at || !strings.Contains(starts[0].Task, reason) {
				t.Fatalf("the retry queued %+v, want one %s start for %s with %q", starts, tc.role, tc.at, reason)
			}
			if line := logged.String(); !strings.Contains(line, retryReleaseLog) || !strings.Contains(line, reason) || strings.Contains(line, retryRestartLog) {
				t.Errorf("the log of the retry = %q, want %q with %q and no %q", line, retryReleaseLog, reason, retryRestartLog)
			}
		})
	}
}

// If no task runs a step for the requested role but a stopped task stands at that role's step,
// restartWorkedPhase sends intake.RetryOrEscalate for the stopped task. planHoldRefusal returns
// 409 TASK_STOPPED naming that task, without starting a worker or moving the issue. Both cases
// stop task b, `implementer reviewer`, at review. When task a is implementing, the issue stays
// in implementing, and task z, needing a and b and not started, is the plan's one task that no
// task needs, as intake requires (record.HoldPlanSinks). When b is the only task, the issue stays
// held from reviewing.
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
			b, {id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting}},
			phase.Implementing, nil},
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
