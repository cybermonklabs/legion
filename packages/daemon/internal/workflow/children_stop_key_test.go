package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The admission pass's stop of an issue whose key claim.IsIssueKey refuses (the admit tests'
// lingering root) for an open child retires its stopped phase's task and sends the phase-ended
// message, each in a row naming no claim. Such an issue has no claim token, so the stop reads no
// worker for it (recordsSteps), where reading the role's own token failed the whole fact.
func TestAStopForChildrenOfAnIssueWhoseKeyNamesNoClaimNamesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-LINGER"
	stepRootOf(t, pool, key, phase.Implementing)
	engine := readsAfter(3 * time.Minute)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: "LEGION-209", Status: "todo"}}, nil)
		if err == nil && !moved {
			return fmt.Errorf("the stop left %s in %s, want it moved to awaiting_children", key, issue.Phase)
		}
		return err
	}); err != nil {
		t.Fatalf("the stop of %s for LEGION-209: %v", key, err)
	}
	var retired []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindSupervise)) {
		var request record.SuperviseRequest
		if err := json.Unmarshal(row.payload, &request); err != nil {
			t.Fatalf("decode supervise row %d: %v", row.id, err)
		}
		if request.Op == "retire_task" {
			retired = append(retired, request)
		}
	}
	if len(retired) != 1 || retired[0].Role != claim.RoleImplementer || retired[0].Claim != "" {
		t.Fatalf("the stop's retire rows = %+v, want one of the implementer's task naming no claim", retired)
	}
	if ended := cwPhaseEnded(t, pool, key); len(ended) != 1 || ended[0].Role != claim.RoleImplementer || ended[0].Claim != "" {
		t.Fatalf("the stop's phase-ended messages = %+v, want one to the implementer naming no claim", ended)
	}
}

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
			return engine.leave(ctx, tx, issue, record.DoneStatus)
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
	t.Run("retroHoldsRole", func(t *testing.T) {
		pool := migratedPool(t)
		issue := stepRootOf(t, pool, key, phase.Done)
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			ctx := t.Context()
			records := record.NewStore()
			if err := records.MarkRetroStarted(ctx, tx, key, issue.Generation, issue.Tree, retroOpened); err != nil {
				return err
			}
			return records.OpenRetroAfterClose(ctx, tx, key, issue.Generation, issue.Tree, retroOpened, retroOpened.Add(time.Hour), agent, 0)
		})
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			held, err := engine.retroHoldsRole(ctx, tx, issue, claim.RoleTester)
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
			token, session, err := engine.reviewersClaim(ctx, tx, issue)
			if err == nil && (token != "" || session != "") {
				return fmt.Errorf("the reviewer has claim %q and session %q, want both empty", token, session)
			}
			return err
		})
	})
	t.Run("tellStuckMergeState", func(t *testing.T) {
		pool, row := reviewIssue(t)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.tellStuckMergeState(ctx, tx, issue, row, stuck, "the reviewer")
		})
		if rows := issueOutboxOf(t, pool, key, string(record.OutboxKindRoleMessage)); len(rows) != 0 {
			t.Fatalf("the merge state queued %d role messages, want none without a reviewer claim", len(rows))
		}
		wantNotice(t, pool)
	})
	t.Run("tellStuckReview", func(t *testing.T) {
		pool, _ := reviewIssue(t)
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.tellStuckReview(ctx, tx, issue, stuck, "the reviewer")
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
	t.Run("endLook", func(t *testing.T) {
		pool := migratedPool(t)
		stepRoot(t, pool, phase.Implementing)
		child := stepChild(t, pool, key, phase.Done, nil)
		openCheck(t, pool, child)
		check := lookBootCheck()
		if result, err := intake.ApplyFact(t.Context(), pool, "daemon", "look-bound:"+key, intake.CheckLookEnded{
			Issue: key, Look: check.Looks, OpenedAt: check.OpenedAt, Cause: "look bound",
		}, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("end the open look of %s = %+v, %v", key, result.Refusal, err)
		}
		if retired := superviseRowsOf(t, pool, key, "retire_look"); len(retired) != 1 || retired[0].Role != check.Role || retired[0].Claim != "" {
			t.Fatalf("retire_look rows = %+v, want one of %s naming no claim", retired, check.Role)
		}
	})
}
