package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The operator's retry starts the worker of the phase the issue stands in, or the phase it is
// held from, and releases that hold. A role that works neither is refused, and a closed issue or
// lingering tree starts nothing; each refusal keeps the issue's phase unchanged.
func TestTheOperatorsRestartOfAPhaseStartsItsWorkerWithThePhasesTask(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	until := time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		issue     record.Issue
		role      claim.Role
		lingers   bool
		wantPhase phase.Phase
		wantCode  string
	}{
		{
			name:      "the issue stands in the phase",
			issue:     record.Issue{Phase: phase.Implementing},
			role:      claim.RoleImplementer,
			wantPhase: phase.Implementing,
		},
		{
			name:      "the issue is held from the phase",
			issue:     record.Issue{Phase: phase.Held, Hold: &record.Hold{From: phase.Testing}},
			role:      claim.RoleTester,
			wantPhase: phase.Testing,
		},
		{
			name:      "another role's phase",
			issue:     record.Issue{Phase: phase.Testing},
			role:      claim.RoleImplementer,
			wantPhase: phase.Testing,
			wantCode:  "PHASE_NOT_RESTARTED",
		},
		{
			// Admitted is the architect's own phase, its admission, where today's line names no
			// step's role (record.Issue.RunWorkerAt), so no phase worker works it.
			name:      "the architect's own phase, admitted",
			issue:     record.Issue{Phase: phase.Admitted},
			role:      claim.RolePlanner,
			wantPhase: phase.Admitted,
			wantCode:  "PHASE_NOT_RESTARTED",
		},
		{
			name:      "an issue that left the workflow",
			issue:     record.Issue{Phase: phase.Done, Status: "done"},
			role:      claim.RoleImplementer,
			wantPhase: phase.Done,
			wantCode:  "PHASE_NOT_RESTARTED",
		},
		{
			name:      "a lingering tree, which holds every member where it stood",
			issue:     record.Issue{Phase: phase.Implementing},
			role:      claim.RoleImplementer,
			lingers:   true,
			wantPhase: phase.Implementing,
			wantCode:  "TREE_LINGERING",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			rootIssue := record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
			if tc.lingers {
				rootIssue.Phase, rootIssue.Status, rootIssue.LingerUntil = phase.Done, "done", &until
			}
			seedAt(t, pool, rootIssue, rootIssue.Phase)
			child := tc.issue
			child.Key, child.Repo, child.DefaultBranch, child.GitHubRepo = "LEGION-209", "acme/widgets", "main", "acme/widgets"
			child.Tree, child.Parent, child.Project, child.Title, child.Generation, child.Rank = root, &root, "LEGION", "child", 1, "V"
			if child.Status == "" {
				child.Status = "in_progress"
			}
			seedAt(t, pool, child, child.Phase)

			result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "operator-restart",
				intake.RestartPhase{Issue: child.Key, Role: tc.role}, testEngine(config.DesignGateRootIssues, nil), admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact the operator's restart: %v", err)
			}

			var gotPhase phase.Phase
			var heldFrom *string
			if err := pool.QueryRow(ctx, "select phase, held_from from issues where key = $1", child.Key).Scan(&gotPhase, &heldFrom); err != nil {
				t.Fatalf("read the child: %v", err)
			}
			starts := superviseRowsOf(t, pool, child.Key, "start")
			if tc.wantCode != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.wantCode {
					t.Fatalf("the restart answered %+v, want a %s refusal", result.Refusal, tc.wantCode)
				}
				if gotPhase != tc.wantPhase || len(starts) != 0 {
					t.Fatalf("the refused restart left the child in %s with %+v queued, want %s and nothing started", gotPhase, starts, tc.wantPhase)
				}
				return
			}
			if result.Refusal != nil {
				t.Fatalf("the restart was refused: %+v", result.Refusal)
			}
			if gotPhase != tc.wantPhase || heldFrom != nil {
				t.Fatalf("after the restart the child is in %s held from %v, want %s and no hold", gotPhase, heldFrom, tc.wantPhase)
			}
			if len(starts) != 1 || starts[0].Role != tc.role || starts[0].Phase != tc.wantPhase {
				t.Fatalf("the restart queued %+v, want one start of the %s on %s", starts, tc.role, tc.wantPhase)
			}
			if !strings.Contains(starts[0].Task, operatorRetryReason) {
				t.Fatalf("the restart's task %q does not carry the operator's reason %q", starts[0].Task, operatorRetryReason)
			}
		})
	}
}

// The operator's restart of a phase its issue stands in releases no hold, since none was there,
// so the line it logs says the phase was restarted and never that a held phase was released
// (dispatch://INFRA-5649 R2). The same restart of an issue held from that phase is the control:
// it releases the hold, and says so.
func TestARestartOfAPhaseNotHeldLogsNoRelease(t *testing.T) {
	t.Parallel()
	root := "LEGION-208"
	const (
		released  = "workflow: a held phase is released"
		restarted = "workflow: a phase its issue stands in is restarted"
	)
	for _, tc := range []struct {
		name     string
		issue    record.Issue
		want     string
		mustMiss string
	}{
		{name: "the issue stands in the phase", issue: record.Issue{Phase: phase.Implementing}, want: restarted, mustMiss: released},
		{name: "the issue is held from the phase", issue: record.Issue{Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}},
			want: released, mustMiss: restarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			child := tc.issue
			child.Key, child.Repo, child.DefaultBranch, child.GitHubRepo = "LEGION-209", "acme/widgets", "main", "acme/widgets"
			child.Tree, child.Parent, child.Project, child.Title, child.Generation, child.Rank, child.Status = root, &root, "LEGION", "child", 1, "V", "in_progress"
			seedAt(t, pool, child, child.Phase)

			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "operator-restart",
				intake.RestartPhase{Issue: child.Key, Role: claim.RoleImplementer},
				testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil))), admissionStub{})
			if err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact the operator's restart = %+v, %v; want it applied", result.Refusal, err)
			}

			line := logged.String()
			if !strings.Contains(line, tc.want) || !strings.Contains(line, "the operator retried this phase's worker") {
				t.Errorf("the log of the restart = %q, want %q with the operator's reason", line, tc.want)
			}
			if strings.Contains(line, tc.mustMiss) {
				t.Errorf("the log of the restart = %q, want no %q", line, tc.mustMiss)
			}
		})
	}
}

// The operator's restart of a role whose step no task runs, but a stopped task stands at, is read
// on that stopped task (scopeOfRole, through its fallback heldOrStoppedOf) and refused as a
// retry of a stopped task is (planHoldRefusal): 409 TASK_STOPPED naming the task, nothing started
// and the issue where it stood. Each row stops task b, `implementer reviewer`, at its review, and
// restarts the reviewer. In the row of two tasks, task a runs at its implementer's step, so the
// issue stands in implementing, and task z, needing a and b and not started, is the plan's one task
// that no task needs, as intake requires (record.HoldPlanSinks); in the twin b is the plan's one
// task, and the issue is held from reviewing for it.
//
// The fault it catches is the stopped task's role read at the phase its copy stands in, held,
// where no role works, so the restart is read on the task that stands where the issue stands (its
// control: heldOrStoppedOf reading s.walk.endingRole(s.issue.Phase), which refuses the row of two
// tasks PHASE_NOT_RESTARTED, on a's implementing, and never reaches b's stop).
func TestTheOperatorsRestartOfAStoppedTasksRoleIsReadOnThatTask(t *testing.T) {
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

			result := applyFacts(t, pool, engine)("restart", intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer})

			if result.Refusal == nil || result.Refusal.Code != "TASK_STOPPED" || !strings.HasPrefix(result.Refusal.Message, stopped) {
				t.Fatalf("the reviewer's restart = %+v, want TASK_STOPPED naming task b's stop", result.Refusal)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != tc.at || len(roleStartsOf(t, pool, root.Key, claim.RoleReviewer)) != 0 {
				t.Fatalf("the refused restart left %s in %s with the reviewer's starts %+v, want %s and nothing started",
					root.Key, issue.Phase, roleStartsOf(t, pool, root.Key, claim.RoleReviewer), tc.at)
			}
		})
	}
}
