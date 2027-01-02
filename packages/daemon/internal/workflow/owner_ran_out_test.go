package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// ranOutOwner is the child whose own architect owns its acceptance in the ran-out owner scenarios.
const ranOutOwner = "LEGION-209"

// seedOwnerAtItsAcceptance seeds the root LEGION-208 in implementing and its child ranOutOwner in accepting, with no
// hold, so the child's own architect owns that acceptance.
func seedOwnerAtItsAcceptance(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedAt(t, pool, record.Issue{Key: ranOutOwner, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "V"}, phase.Accepting)
	return pool
}

// ownerStarts counts the starts of ranOutOwner's architect the outbox holds.
func ownerStarts(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	starts := 0
	for _, row := range queuedRows(t, pool) {
		if start, ok := row.payload.(record.SuperviseRequest); ok && row.issue == ranOutOwner && start.Op == "start" && start.Role == claim.RoleArchitect {
			starts++
		}
	}
	return starts
}

// A child's own architect that fails at its acceptance because a failure budget ran out is not started again. The
// worker-died notice goes to the architect above, and it is the only word that architect gets that the owner will
// not come back, so it says so and asks for a person. The control fails for a cause no failure budget counts: the
// owner starts again, and the notice says that.
// No failure budget ends an architect now, so such a failure is one a release before INFRA-3570's hourly hold ended
// the owner's claim with; the fact here is applied as the boot applies it.
func TestAChildsOwnerWhoseBudgetRanOutAtItsAcceptanceTellsTheArchitectAboveItDoesNotStartAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason string
		starts int
		want   string
	}{
		{
			name: "its launch failures ran out", reason: "launch failures ran out: a provider error that cannot clear ended the architect's turn", starts: 0,
			want: "LEGION-209's own architect failed at its acceptance, which only it is told, and the failure ran out its failure budget, " +
				"so the daemon does not start it again; its notices come to you. Ask a person whether to retry it or to move LEGION-209 to the backlog or the icebox",
		},
		{
			name: "control: a cause no failure budget counts", reason: "a provider error that cannot clear ended the architect's turn", starts: 1,
			want: "LEGION-209's own architect failed at its acceptance, which only it is told: the daemon starts it again now, and its notices come to you until it runs again. " +
				"Where it fails at each start for a cause that stays, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, ask a person whether to move LEGION-209 to the backlog or the icebox",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedOwnerAtItsAcceptance(t)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "owner-failed",
				intake.ClaimFailed{Issue: ranOutOwner, Role: claim.RoleArchitect, Reason: tc.reason},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the owner's failed claim: %v", err)
			}
			want := []record.OutboxPayload{record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Accepting, Reason: tc.want}}
			if got := noticeRows(t, pool); !sameNotices(got, want) {
				t.Fatalf("after the owner failed with %q the notice rows are %+v, want %+v", tc.reason, got, want)
			}
			if got := ownerStarts(t, pool); got != tc.starts {
				t.Fatalf("after the owner failed with %q the outbox holds %d starts of it, want %d", tc.reason, got, tc.starts)
			}
		})
	}
}

// The boot's repair starts again the owner that a release before left failed at its acceptance, unless its failure
// ran out a failure budget: that start would hand the owner a fresh budget at each boot, for as long as the issue is
// open. The control's failure is a cause no failure budget counts, and the repair starts that owner again once.
// The stored failed claim is one a release before the hourly hold ended, as no failure budget ends an architect now.
func TestTheBootRepairDoesNotStartAgainAnOwnerWhoseBudgetRanOutAtItsAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure string
		starts  int
	}{
		{name: "its launch failures ran out", failure: "launch failures ran out: a provider error that cannot clear ended the architect's turn", starts: 0},
		{name: "its deaths with work outstanding ran out", failure: "deaths with work outstanding ran out", starts: 0},
		{name: "control: a cause no failure budget counts", failure: "a provider error that cannot clear ended the architect's turn", starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedOwnerAtItsAcceptance(t)
			if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', 'LEGION-208', $2, 'architect', 1, 'ses-owner', '/sessions/ses-owner.jsonl', 'failed', $3, 2, 0, 0, 0)`,
				treeRoleToken(t, ranOutOwner, claim.RoleArchitect), ranOutOwner, tc.failure); err != nil {
				t.Fatalf("seed the owner's failed claim: %v", err)
			}
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "daemon", "owners-acceptance-repair:LEGION",
				intake.OwnersAcceptanceRepair{}, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the boot's repair: %v", err)
			}
			if got := ownerStarts(t, pool); got != tc.starts {
				t.Fatalf("the boot's repair of an owner failed with %q queued %d starts of it, want %d", tc.failure, got, tc.starts)
			}
		})
	}
}
