package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A key that names no claim has no worker even where the record holds a role's row.
func TestAnIssueWhoseKeyNamesNoClaimReadsNoStepWorker(t *testing.T) {
	t.Parallel()
	const key = "LEGION-LINGER"
	engine := readsAfter(3 * time.Minute)
	agent := seededClaim(t, claim.RoleTester)
	openCheck := func(t *testing.T, pool *pgxpool.Pool, issue record.Issue) {
		t.Helper()
		check := lookBootCheck()
		check.Issue, check.Tree, check.OpenedGeneration = issue.Key, issue.Tree, issue.Generation
		putProductionCheck(t, pool, check)
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: check.Role})
	}
	reviewIssue := func(t *testing.T) (*pgxpool.Pool, record.PhaseRow) {
		t.Helper()
		pool := migratedPool(t)
		stepRootOf(t, pool, key, phase.Reviewing)
		row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: "head"}}
		seedPhase(t, pool, row)
		return pool, row
	}
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: "head", state: "blocked", reason: "GitHub answers blocked"}
	wantNotice := func(t *testing.T, pool *pgxpool.Pool) {
		t.Helper()
		notices := reviewStuckNotices(t, pool)
		if len(notices) != 1 || notices[0].Reason != stuck.reason || notices[0].Topic != "" {
			t.Fatalf("review notices = %+v, want one stuck review notice with no topic", notices)
		}
	}

	t.Run("leave", func(t *testing.T) {
		pool := migratedPool(t)
		stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, key, phase.Done, nil)
		seedPR(t, pool, record.PullRequest{Issue: key, Repo: child.Repo, Number: 43, State: record.PullRequestMerged,
			Base: child.DefaultBranch, MergeSHA: "merge-43", Failing: []string{}})
		openCheck(t, pool, child)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.leave(ctx, tx, issue, record.DoneStatus, "a test")
		})
		if rows := issueOutboxOf(t, pool, key, string(record.OutboxKindIssueSuspend)); len(rows) != 1 {
			t.Fatalf("the leave queued %d issue suspensions, want one because no claim was spared", len(rows))
		}
		// claimTargets names no role's worker for such a key, so the close reaches no claim: a
		// target of the empty worker would queue an issue_close row naming no claim for each role.
		if closes := superviseRowsOf(t, pool, key, "issue_close"); len(closes) != 0 {
			t.Fatalf("the leave queued the issue closes %+v, want none: an issue whose key names no claim has no worker to close", closes)
		}
	})
	t.Run("retroHoldsCheck", func(t *testing.T) {
		pool := migratedPool(t)
		issue := stepRootOf(t, pool, key, phase.Done)
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			ctx := t.Context()
			records := record.NewStore()
			// A run the record holds no row of gets its start at the retro's first, on the line of
			// the release before, as the workflow's markRunStartedAtRetro writes it.
			if err := records.MarkRunStarted(ctx, tx, key, issue.Generation, issue.Tree, retroOpened, false); err != nil {
				return err
			}
			retro := record.TaskRetroKey{Issue: key, Generation: issue.Generation, Task: plan.DefaultTask}
			if err := records.MarkTaskRetroStarted(ctx, tx, retro, retroOpened); err != nil {
				return err
			}
			return records.OpenTaskRetro(ctx, tx, retro, issue.Tree, retroOpened, retroOpened.Add(time.Hour), agent, 0)
		})
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			held, err := engine.retroHoldsCheck(ctx, tx, issue, record.ProductionCheck{Role: claim.RoleTester, Generation: issue.Generation})
			if err == nil && held {
				return fmt.Errorf("the tester holds the retro without a worker")
			}
			return err
		})
	})
	t.Run("stopIssueAfterRetro", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, key, phase.Done, nil)
		openCheck(t, pool, child)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.stopIssueAfterRetro(ctx, tx, issue, root, record.RunRetro{Agent: agent, Outcome: record.RetroOutcomeStopped})
		})
		if closes := superviseRowsOf(t, pool, key, "issue_close"); len(closes) != 1 || closes[0].Role != claim.RoleTester {
			t.Fatalf("the retro's end queued %+v, want one close of its tester because the check has no worker", closes)
		}
	})
	t.Run("reviewersClaim", func(t *testing.T) {
		pool, _ := reviewIssue(t)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.standingScope(ctx, tx, issue)
			if err != nil {
				return err
			}
			token, err := engine.reviewersClaim(ctx, tx, s)
			if err == nil && token != "" {
				return fmt.Errorf("the reviewer has claim %q, want none", token)
			}
			return err
		})
	})
	t.Run("tellStuckMergeState", func(t *testing.T) {
		pool, row := reviewIssue(t)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.standingScope(ctx, tx, issue)
			if err != nil {
				return err
			}
			return engine.tellStuckMergeState(ctx, tx, s, row, stuck, "the reviewer")
		})
		if rows := issueOutboxOf(t, pool, key, string(record.OutboxKindRoleMessage)); len(rows) != 0 {
			t.Fatalf("the merge state queued %d role messages, want none without a reviewer claim", len(rows))
		}
		wantNotice(t, pool)
	})
	t.Run("tellStuckReview", func(t *testing.T) {
		pool, _ := reviewIssue(t)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.standingScope(ctx, tx, issue)
			if err != nil {
				return err
			}
			return engine.tellStuckReview(ctx, tx, s, stuck, "the reviewer")
		})
		wantNotice(t, pool)
	})
	t.Run("stepMovedRefusal", func(t *testing.T) {
		pool := migratedPool(t)
		stepRootOf(t, pool, key, phase.Testing)
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester})
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.standingScope(ctx, tx, issue)
			if err != nil {
				return err
			}
			refusal, err := engine.stepMovedRefusal(ctx, tx, s, claim.RoleTester, agent)
			if err == nil && refusal != nil {
				return fmt.Errorf("the restart was refused with %+v, want no refusal without a worker", refusal)
			}
			return err
		})
	})
}
