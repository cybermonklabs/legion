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
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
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
	t.Run("technical review point", func(t *testing.T) {
		pool := migratedPool(t)
		issue := stepRootAt(t, pool, key, phase.Admitted, 2)
		// Keep a legacy issue with no plan rows. seedAt would insert a plan and
		// change the taskless wait's subject.
		seedRecord(t, pool, func(tx pgx.Tx) error {
			ctx, records := t.Context(), record.NewStore()
			stored, err := records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if stored == nil {
				return fmt.Errorf("read issue %s before seeding its standing: no row", key)
			}
			return records.PutStanding(ctx, tx, *stored, record.PhaseCopy{Phase: phase.Reviewing})
		})
		pr := record.PullRequest{Issue: key, Repo: issue.Repo, Number: 42,
			Branch: claim.IssueBranch(key), Base: issue.DefaultBranch, State: record.PullRequestOpen,
			HeadSHA: "head", ConflictingHead: "head"}
		seedPR(t, pool, pr)
		due := engine.Now()
		completed := due.Add(-30 * time.Minute)
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer,
			CompletedAt: completed, HandoffCommit: pr.HeadSHA, HandoffRecord: "review", HandoffVersion: 1,
			Decision: &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{
				Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, HandoffRecord: "review", HandoffVersion: 1,
			}}})
		migrateLegacyTechnicalReads(t, pool)
		const reviewPlace = 4
		const subject = key + "//4/technical-read"
		point := checkClaimlessReviewPoint(t, pool, engine, issue, pr, reviewPlace, subject, completed, due)
		if notices := reviewStuckNotices(t, pool); len(notices) != 0 {
			t.Errorf("review notices before delivery = %+v, want none", notices)
		}
		if applied := heldReleaseDuePoints(t, pool, engine, key); len(applied) != 1 ||
			applied[0] != "technical_read "+subject+" work" {
			t.Fatalf("points applied = %q, want the work point of %s", applied, subject)
		}
		if notices := reviewStuckNotices(t, pool); len(notices) != 1 || notices[0].Reason == "" ||
			notices[0].Summary != "the wait for a merge-state answer expired" || notices[0].Topic != "" ||
			notices[0].Role != claim.RoleReviewer || notices[0].Phase != phase.Reviewing {
			var effects []byte
			err := pool.QueryRow(t.Context(), `select effects from core_events where core = $1 and subject = $2 and key = $3`,
				point.Core, key, fmt.Sprintf("point:%s:%d", point.Project, point.ID)).Scan(&effects)
			t.Fatalf("review notices = %+v, want one expiry notice with no topic; committed point effects = %s (read error: %v)", notices, effects, err)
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

func checkClaimlessReviewPoint(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, pr record.PullRequest,
	reviewPlace int64, subject string, completed, due time.Time,
) record.CorePoint {
	t.Helper()
	rows := issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindCorePoint))
	if len(rows) != 1 {
		t.Fatalf("queued point rows = %d, want one for %s", len(rows), subject)
	}
	payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[0].id, Kind: record.OutboxKindCorePoint, Issue: issue.Key, Payload: rows[0].payload})
	if err != nil {
		t.Fatalf("decode queued review point: %v", err)
	}
	point := payload.(record.CorePoint)
	if point.Core != workflowcore.Name || point.Project != issue.Project || point.Point != "work" ||
		point.Obligation.Kind != "technical_read" || point.Obligation.Subject != subject || point.Obligation.Episode <= 0 ||
		point.Due != due.UnixMilli() || !rows[0].nextAt.Equal(due) {
		t.Errorf("queued review point = %+v, next_at = %s; want %s's technical work point due at %s", point, rows[0].nextAt, subject, due)
	}

	var loaded coreworkflow.State
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		kinds := []record.OutboxKind{record.OutboxKindCorePoint}
		early, err := records.DueRows(ctx, tx, issue.Project, issue.Key, kinds, due.Add(-time.Millisecond))
		if err != nil {
			return err
		}
		ready, err := records.DueRows(ctx, tx, issue.Project, issue.Key, kinds, due)
		if err != nil {
			return err
		}
		if len(early) != 0 || len(ready) != 1 || ready[0].ID != rows[0].id {
			t.Errorf("point rows before due = %+v, at due = %+v; want none before and only row %d at due", early, ready, rows[0].id)
		}

		var generation uint64
		if err := tx.QueryRow(ctx, `select generation from core_live_obligations
			where core = $1 and project = $2 and issue = $3 and kind = $4 and subject = $5 and episode = $6`,
			point.Core, point.Project, issue.Key, point.Obligation.Kind, subject, point.Obligation.Episode).Scan(&generation); err != nil {
			return fmt.Errorf("read the queued review point's live obligation: %w", err)
		}
		if generation != issue.Generation {
			t.Errorf("live obligation generation = %d, want %d", generation, issue.Generation)
		}

		var body []byte
		if err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2`,
			workflowcore.Name, issue.Project).Scan(&body); err != nil {
			return fmt.Errorf("read durable work point: %w", err)
		}
		var project composed.WorkflowState
		if err := json.Unmarshal(body, &project); err != nil {
			return fmt.Errorf("decode durable work point: %w", err)
		}
		want := composed.Entry{ID: composed.ID{Kind: "technical_read", Subject: subject, Episode: point.Obligation.Episode},
			Created: workflowcore.TimeOf(completed), WorkPoint: workflowcore.TimeOf(due)}
		if entries := project.Table.Entries; len(entries) != 1 || entries[0] != want {
			t.Errorf("durable obligation entries = %+v, want one work-only entry %+v", entries, want)
		}

		var kept corerun.Kept[coreworkflow.Effect]
		if err := tx.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2`,
			workflowcore.Name, issue.Key).Scan(&kept.Now, &kept.Minted); err != nil {
			return fmt.Errorf("read review point runner state: %w", err)
		}
		event := coreworkflow.NewWorkPoint(workflowcore.TimeOf(time.UnixMilli(point.Due)),
			point.Obligation.Kind, point.Obligation.Subject, point.Obligation.Episode)
		loaded, err = workflowcore.New(adapterStore(engine), engine).Load(ctx, tx, issue.Key, event, kept)
		return err
	})

	if loaded.Generation != int64(issue.Generation) {
		t.Errorf("loaded generation = %d, want the issue's generation %d", loaded.Generation, issue.Generation)
	}
	if loaded.OutOfWorkflow || loaded.Lingers || loaded.Owner != "" || loaded.OwnArchitect != "" {
		t.Errorf("loaded mode: out of workflow=%t, lingers=%t, owner=%q, own architect=%q; want active, not lingering, no claims",
			loaded.OutOfWorkflow, loaded.Lingers, loaded.Owner, loaded.OwnArchitect)
	}
	if tasks := loaded.Tasks; len(tasks) != 1 || tasks[0].ID != "" || tasks[0].State != coreworkflow.TaskRunning ||
		tasks[0].At != reviewPlace || int64(len(tasks[0].Line)) < reviewPlace ||
		tasks[0].Line[reviewPlace-1].Phase != coreworkflow.Reviewing || tasks[0].Line[reviewPlace-1].Role != coreworkflow.Reviewer ||
		tasks[0].Line[reviewPlace-1].Claim != "" {
		t.Errorf("loaded tasks = %+v, want the legacy task running at reviewer place %d with no worker claim", tasks, reviewPlace)
	}
	wait := coreworkflow.DeferredStuck{Repo: pr.Repo, Number: int64(pr.Number), Head: pr.HeadSHA,
		Record: "review", Version: 1, Episode: point.Obligation.Episode}
	if rows := loaded.Rows; len(rows) != 1 || rows[0].Task != "" || rows[0].Role != coreworkflow.Reviewer || rows[0].Place != reviewPlace ||
		rows[0].Record != wait.Record || rows[0].Version != wait.Version || rows[0].Commit != pr.HeadSHA ||
		rows[0].Completed != workflowcore.TimeOf(completed) || rows[0].Decision.Deferred != wait {
		t.Errorf("loaded reviewer rows = %+v, want the completed handoff at place %d with deferred read %+v", rows, reviewPlace, wait)
	}
	if pull := loaded.TechnicalReadPull; pull.Repo != pr.Repo || pull.Number != int64(pr.Number) || pull.Head != pr.HeadSHA ||
		pull.State != coreworkflow.PullRequestOpen || pull.Task != "" || pull.Branch != pr.Branch || pull.Base != pr.Base ||
		pull.ConflictingHead != pr.ConflictingHead || pull.MergeForward.Head != "" || pull.CommentReviews {
		t.Errorf("loaded awaited pull request = %+v; want open %s#%d at %s, branch %s onto %s, conflict at %s, no merge forward, decisive review mode",
			pull, pr.Repo, pr.Number, pr.HeadSHA, pr.Branch, pr.Base, pr.ConflictingHead)
	}
	return point
}
