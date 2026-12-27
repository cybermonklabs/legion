package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) replacePodForCheck(ctx context.Context, row record.OutboxRow, issue record.Issue,
	check *record.ProductionCheck, slot claim.Agent, pod string) (bool, error) {
	if check == nil || pod == "" || slot == "" || slot != check.FreshWorkerSlot() || r.trees == nil {
		return false, nil
	}
	if _, ok := r.supervisor.deps.Runtime.(runtime.CheckedIssuePodReplacer); !ok {
		return false, nil
	}
	if row.AwaitsPodSince == nil || !r.checkPodLacks(issue.Key, pod, slot, check.Role) {
		return true, nil
	}
	worker, err := claim.AgentToken(r.project, issue.Key, slot)
	if err != nil {
		return false, err
	}
	checkRow := record.CheckPodReplacement{StartRow: row.ID, OpenedAt: check.OpenedAt,
		OpenedGeneration: check.OpenedGeneration, Look: check.Looks, LookID: check.CurrentLookID(),
		Task: check.Task, MergeSHA: check.MergeSHA, Role: check.Role, Claim: worker}
	now := r.now().UTC()
	err = store.TransactScoped(ctx, r.trees.Pool(), "queue a production check's workspace read", treelock.ForIssues(issue.Key), func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, issue.Tree)
		if err != nil || root == nil {
			return err
		}
		checkRow.ClaimLaunch, checkRow.ClaimSession, checkRow.ClaimStartRow, err = checkPodClaim(ctx, tx, r.project, issue.Key, worker)
		if err != nil {
			return err
		}
		payload := record.IssueWorkspaceCheck{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun(),
			Launcher: true, PodUID: pod, CheckReplacement: &checkRow}
		holds, err := r.checkPodReplacementHolds(ctx, tx, issue.Key, payload, nil)
		if err != nil || !holds {
			return err
		}
		_, err = r.trees.ReleaseIdleIssueTx(ctx, tx, r.project, issue.Key, func(view pods.IdleView) (store.IdleReleaseMark, error) {
			view.PodUID = pod
			if !view.Found || view.WorkspaceCheckQueued || view.IssueSuspendQueued ||
				view.Declined.HoldsUnpushedWork(view) || view.Declined.Stands(view, now) {
				return store.IdleReleaseMark{}, nil
			}
			payload.TurnStart = view.NewestTurnStart()
			rows := markRows{issue: issue.Key, act: "read for its production check", now: now}
			if err := rows.add(payload); err != nil {
				return store.IdleReleaseMark{}, err
			}
			pg.OnCommit(ctx, func() { r.wake(issue.Key, record.OutboxKindIssueBundle) })
			return store.IdleReleaseMark{Rows: rows.rows}, nil
		})
		return err
	})
	return true, err
}

func (r *outbox) checkPodLacks(issue, pod string, slot claim.Agent, role claim.Role) bool {
	roles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return false
	}
	current, lack := roles.PodLacks(issue, slot, role)
	return current == pod && lack.Any()
}

func checkPodClaim(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token) (*uint64, string, int64, error) {
	var generation uint64
	var session string
	var started int64
	err := tx.QueryRow(ctx, `select generation, coalesce(session, ''), last_start_row from claims
		where project = $1 and issue = $2 and token = $3`, project, issue, token).Scan(&generation, &session, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", 0, nil
	}
	if err != nil {
		return nil, "", 0, fmt.Errorf("read checker claim %s for pod replacement: %w", token, err)
	}
	return &generation, session, started, nil
}

func (r *outbox) checkPodReplacementHolds(ctx context.Context, tx pgx.Tx, issueKey string, payload record.IssueWorkspaceCheck,
	turnFence *time.Time) (bool, error) {
	fence := payload.CheckReplacement
	issue, err := r.records.Issue(ctx, tx, issueKey)
	if err != nil || issue == nil || issue.Tree != payload.Tree || issue.Generation != payload.Generation || record.VerificationParked(*issue) {
		return false, err
	}
	root, err := r.records.Issue(ctx, tx, payload.Tree)
	if err != nil || root == nil || root.Tree != payload.Tree || root.TreeRun() != payload.TreeGeneration || root.Project != issue.Project {
		return false, err
	}
	check, err := r.records.ProductionCheckAt(ctx, tx, issueKey, fence.OpenedAt)
	look := supervise.CheckLook{Look: fence.Look, OpenedAt: fence.OpenedAt}
	if err != nil || !record.LookHolds(issue, check, fence.Role, look, fence.LookID) {
		return false, err
	}
	if check.Project != issue.Project || check.Tree != issue.Tree || check.Generation != issue.Generation ||
		check.OpenedGeneration != fence.OpenedGeneration || check.Task != fence.Task || check.MergeSHA != fence.MergeSHA || check.FreshWorkerSlot() == "" {
		return false, nil
	}
	worker, err := record.CheckWorker(ctx, r.records, tx, issueKey, issue.Project, *check)
	if err != nil || worker != fence.Claim {
		return false, err
	}
	if slot, ok := worker.Slot(); !ok || slot != check.FreshWorkerSlot() || !r.checkPodLacks(issueKey, payload.PodUID, slot, fence.Role) {
		return false, nil
	}

	var startPayload []byte
	err = tx.QueryRow(ctx, `select o.payload from outbox o where o.id = $1 and o.issue = $2 and `+pods.StartWaitsForPodSQL("o")+` for share`,
		fence.StartRow, issueKey).Scan(&startPayload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read production check start %d of %s: %w", fence.StartRow, issueKey, err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: fence.StartRow, Issue: issueKey, Kind: record.OutboxKindSupervise, Payload: startPayload})
	if err != nil {
		return false, err
	}
	start, ok := decoded.(record.SuperviseRequest)
	if !ok || start.Op != "start" || start.Tree != payload.Tree || start.Generation != payload.Generation || start.Role != fence.Role ||
		start.CheckLook != fence.Look || !start.CheckOpenedAt.Equal(fence.OpenedAt) || start.LookID != fence.LookID ||
		start.Claim != "" && start.Claim != fence.Claim {
		return false, nil
	}
	var held bool
	err = tx.QueryRow(ctx, `with held_claims as materialized (
		select state, locator, last_turn_start from claims where project = $1 and issue = $2 order by token for share)
		select exists (select 1 from held_claims
			where state not in ('queued', 'failed') or locator is not null or last_turn_start > $4::timestamptz)
		or exists (select 1 from project_pauses where lower(project) = $1 and ended_at is null)
		or exists (select 1 from tree_lifecycles where project = $1 and tree = $3 and cleanup_started)`,
		r.project, issueKey, payload.Tree, turnFence).Scan(&held)
	if err != nil || held {
		return false, err
	}
	launch, session, started, err := checkPodClaim(ctx, tx, r.project, issueKey, worker)
	return err == nil && sameCheckClaimLaunch(launch, fence.ClaimLaunch) && session == fence.ClaimSession &&
		started == fence.ClaimStartRow && started < fence.StartRow, err
}

func sameCheckClaimLaunch(a, b *uint64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (r *outbox) readCheckPodWorkspace(ctx context.Context, row record.OutboxRow, payload record.IssueWorkspaceCheck) error {
	readAt := r.now().UTC()
	work, failed := r.readIssueWorkspace(ctx, row.Issue, payload)
	if readOtherPod(payload, work, failed) || failed == nil && work.PodUID != payload.PodUID {
		return nil
	}
	keep := failed != nil || work.HoldsWork()
	var decline store.IdleReleaseDecline
	var hold workflow.IdleHold
	var detail string
	if keep {
		var err error
		decline, hold, detail, err = r.declineFor(ctx, row.Issue, payload, readAt, work, failed)
		if err != nil {
			return err
		}
	}
	return store.TransactScoped(ctx, r.trees.Pool(), "record a production check's workspace read", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		holds, err := r.checkPodReplacementHolds(ctx, tx, row.Issue, payload, &payload.TurnStart)
		if err != nil || !holds {
			return err
		}
		if keep {
			if _, err := r.trees.DeclineLeftPodClose(ctx, r.project, row.Issue, decline); err != nil {
				return err
			}
			if err := store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: r.project, Issue: row.Issue,
				Reason: hold.String(), Detail: detail, At: readAt}); err != nil {
				return err
			}
		} else {
			if err := r.trees.ForgetIdleDecline(ctx, r.project, row.Issue); err != nil {
				return err
			}
			rows := markRows{issue: row.Issue, act: "replace the production check's pod", now: readAt}
			if err := rows.add(record.IssueSuspend{Tree: payload.Tree, Generation: payload.Generation,
				TreeGeneration: payload.TreeGeneration, PodUID: payload.PodUID, TurnStart: &payload.TurnStart,
				CheckReplacement: payload.CheckReplacement}); err != nil {
				return err
			}
			if _, err := r.trees.ReleaseIdleIssueTx(ctx, tx, r.project, row.Issue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
				if view.IssueSuspendQueued || slices.ContainsFunc(view.Claims, func(c pods.IdleClaim) bool { return c.Live() || c.HasProcess }) {
					return store.IdleReleaseMark{}, nil
				}
				return store.IdleReleaseMark{Rows: rows.rows}, nil
			}); err != nil {
				return err
			}
			pg.OnCommit(ctx, func() { r.wake(row.Issue, record.OutboxKindIssueSuspend) })
		}
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

func (r *outbox) replaceCheckedPod(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) error {
	replacer, ok := r.supervisor.deps.Runtime.(runtime.CheckedIssuePodReplacer)
	if !ok {
		return nil
	}
	payload := record.IssueWorkspaceCheck{Tree: value.Tree, Generation: value.Generation, TreeGeneration: value.TreeGeneration,
		PodUID: value.PodUID, CheckReplacement: value.CheckReplacement}
	return replacer.ReplaceCheckedIssuePod(ctx, row.Issue, value.PodUID, func(ctx context.Context, replace func() error) error {
		return store.TransactScoped(ctx, r.trees.Pool(), "replace a production check's pod", treelock.ForIssues(row.Issue), func(ctx context.Context, tx pgx.Tx) error {
			leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
			if err != nil || !leased {
				return err
			}
			holds, err := r.checkPodReplacementHolds(ctx, tx, row.Issue, payload, value.TurnStart)
			if err != nil || !holds {
				return err
			}
			return replace()
		})
	})
}
