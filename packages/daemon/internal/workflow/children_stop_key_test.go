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
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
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
	seedAt(t, pool, stepRootOf(t, pool, key, phase.Implementing), phase.Implementing)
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

// A key that names no claim has no worker even where the record holds a role's row. The reviewer
// claim of a review-App review and the stuck merge state's role message are the workflow core's
// since INFRA-3570 S3, whose isIssueKey sends no role message and names no topic for such a key.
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
			if err := records.MarkRetroStarted(ctx, tx, key, issue.Generation, retroOpened); err != nil {
				return err
			}
			return records.OpenRetroAfterClose(ctx, tx, key, issue.Generation, issue.Tree, retroOpened, retroOpened.Add(time.Hour), agent, 0)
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
	t.Run("deferred review expiry", func(t *testing.T) {
		// There is no runnable review fixture for an invalid issue key: the
		// database loader rejects its step claims. Exercise the notice at the core,
		// on the reviewer's row holding the wait the expiry names.
		const task = "default"
		pr := coreworkflow.PullRequest{State: coreworkflow.PullRequestOpen, Repo: "sjawhar/legion", Number: 42, Head: "head"}
		s := coreworkflow.State{Issue: key, PullRequest: pr, Tasks: []coreworkflow.Task{{
			ID: task, At: 1, State: coreworkflow.TaskRunning, Line: []coreworkflow.LineStep{{
				Phase: coreworkflow.Reviewing, Role: coreworkflow.Reviewer, Claim: string(seededClaim(t, claim.RoleReviewer)),
			}},
		}}, Rows: []coreworkflow.Row{{Task: task, Place: 1, Role: coreworkflow.Reviewer, Commit: pr.Head, Record: "review", Version: 1,
			Decision: coreworkflow.ReviewDecision{Deferred: coreworkflow.DeferredStuck{Repo: pr.Repo, Number: pr.Number, Head: pr.Head,
				Record: "review", Version: 1}}}}}
		_, effects := coreworkflow.Step(s, coreworkflow.NewPullRequest(1, coreworkflow.PullRequestEvent{
			Task: task, PullRequest: pr, Cause: coreworkflow.CauseDeferredReviewExpired,
		}))
		if len(effects) != 1 || effects[0].Kind != coreworkflow.EffectNotice ||
			effects[0].Notice.Kind != coreworkflow.NoticeReviewStuck || effects[0].Notice.Why == "" || effects[0].Notice.Topic != "" {
			t.Fatalf("expiry effects = %+v, want one stuck review notice with no topic", effects)
		}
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
