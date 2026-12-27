package daemon

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (r *outbox) replacePodForCheck(ctx context.Context, row record.OutboxRow, issue record.Issue,
	check *record.ProductionCheck, slot claim.Agent, pod string) (bool, error) {
	if pod == "" || !r.fencesCheckStart(check, slot) {
		return false, nil
	}
	if row.AwaitsPodSince == nil || !r.checkPodLacks(issue.Key, pod, slot, check.Role) {
		return true, nil
	}
	worker, err := claim.AgentToken(r.project, issue.Key, slot)
	if err != nil {
		return false, err
	}
	now := r.now().UTC()
	err = store.TransactScoped(ctx, r.trees.Pool(), "queue a production check's Pod replacement", treelock.ForIssues(issue.Key), func(ctx context.Context, tx pgx.Tx) error {
		payload, err := r.checkPodStart(ctx, tx, issue, row.ID, check, worker, pod)
		if err != nil || payload.CheckReplacement == nil {
			return err
		}
		holds, err := r.checkPodReplacementHolds(ctx, tx, issue.Key, payload, nil, false)
		if err != nil || !holds {
			return err
		}
		start, err := record.FencedCheckStart(ctx, tx, r.project, issue.Key, row.ID)
		if err != nil {
			return err
		}
		if start == nil {
			guard := record.CheckStartRound{TreeGeneration: payload.TreeGeneration}
			kept, err := record.PutCheckStartRound(ctx, tx, r.project, issue.Key, row.ID, row, now, nil, guard)
			if err != nil {
				return err
			}
			if !kept {
				return checkPodRoundWait(issue.Key, check.Role, "the leased start changed before its fence was saved")
			}
		} else if start.RoundFence.TreeGeneration != payload.TreeGeneration || start.RoundFence.PodUID != "" {
			return nil
		}
		_, err = r.trees.ReleaseIdleIssueTx(ctx, tx, r.project, issue.Key, func(view pods.IdleView) (store.IdleReleaseMark, error) {
			if !view.Found || view.WorkspaceCheckQueued || view.IssueSuspendQueued {
				return store.IdleReleaseMark{}, nil
			}
			turn := view.NewestTurnStart()
			rows := markRows{issue: issue.Key, act: "replace the production check's Pod", now: now}
			if err := rows.add(record.IssueSuspend{Tree: payload.Tree, Generation: payload.Generation,
				TreeGeneration: payload.TreeGeneration, PodUID: pod, TurnStart: &turn, CheckReplacement: payload.CheckReplacement}); err != nil {
				return store.IdleReleaseMark{}, err
			}
			pg.OnCommit(ctx, func() { r.wake(issue.Key, record.OutboxKindIssueSuspend) })
			return store.IdleReleaseMark{Rows: rows.rows}, nil
		})
		return err
	})
	return true, err
}

func (r *outbox) checkPodStart(ctx context.Context, tx pgx.Tx, issue record.Issue, start int64,
	check *record.ProductionCheck, worker claim.Token, pod string) (record.IssueWorkspaceCheck, error) {
	root, err := r.records.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || root.Project != issue.Project || root.Tree != issue.Tree {
		return record.IssueWorkspaceCheck{}, err
	}
	launch, session, started, err := checkPodClaim(ctx, tx, r.project, issue.Key, worker)
	if err != nil {
		return record.IssueWorkspaceCheck{}, err
	}
	return record.IssueWorkspaceCheck{
		Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun(), Launcher: true, PodUID: pod,
		CheckReplacement: &record.CheckPodReplacement{
			StartRow: start, OpenedAt: check.OpenedAt, OpenedGeneration: check.OpenedGeneration,
			Look: check.Looks, LookID: check.CurrentLookID(), Task: check.Task, MergeSHA: check.MergeSHA,
			Role: check.Role, Claim: worker, ClaimLaunch: launch, ClaimSession: session, ClaimStartRow: started,
		},
	}, nil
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
	turnFence *time.Time, replay bool) (bool, error) {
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
	// A checked replay already holds the launch turn for its exact marked Pod.
	if slot, ok := worker.Slot(); !ok || slot != check.FreshWorkerSlot() ||
		(!replay && !r.checkPodLacks(issueKey, payload.PodUID, slot, fence.Role)) {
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

type checkRoundRuntime interface {
	runtime.IssuePodReader
	runtime.IssuePodDriftReader
	runtime.CheckedIssuePodReplacer
}

func (r *outbox) fencesCheckStart(check *record.ProductionCheck, slot claim.Agent) bool {
	if check == nil || slot == "" || slot != check.FreshWorkerSlot() || r.trees == nil {
		return false
	}
	_, ok := r.supervisor.deps.Runtime.(checkRoundRuntime)
	return ok
}

func checkPodRoundWait(issue string, role claim.Role, reason string) error {
	return wait.Errorf("%s%s of %s: %s: %w", pods.StartWaitsForPodPrefix, role, issue, reason, runtime.ErrAwaitsPodUpdate)
}

func checkPodOperation(issue string, payload record.IssueWorkspaceCheck) runtime.RoundOperation {
	check := payload.CheckReplacement
	// This belongs to the start, not any temporary outbox lease or the claim state that the start changes.
	return runtime.RoundOperation(fmt.Sprintf("production/%q/%q/%d/%d/%q/%d/%d/%d/%q/%q/%q/%q",
		issue, payload.Tree, payload.Generation, payload.TreeGeneration, payload.PodUID, check.StartRow,
		check.OpenedGeneration, check.Look, check.LookID, check.Task, check.MergeSHA, check.Claim))
}

func (r *outbox) prepareCheckStartRound(ctx context.Context, row record.OutboxRow, issue record.Issue,
	check *record.ProductionCheck, slot claim.Agent, worker claim.Token) error {
	if !r.fencesCheckStart(check, slot) {
		return nil
	}
	rt := r.supervisor.deps.Runtime.(checkRoundRuntime)
	hold := func(reason string) error { return checkPodRoundWait(issue.Key, check.Role, reason) }
	return store.TransactScoped(ctx, r.trees.Pool(), "prepare the production start's pod fence", treelock.ForIssues(issue.Key), func(ctx context.Context, tx pgx.Tx) error {
		state, err := r.checkPodStart(ctx, tx, issue, row.ID, check, worker, "")
		if err != nil {
			return err
		}
		if state.CheckReplacement == nil || state.CheckReplacement.ClaimStartRow > row.ID {
			return hold("the current claim did not confirm this start")
		}
		current, err := liveFencedCheck(ctx, tx, r.records, issue.Key, worker, state.Tree, state.Generation,
			state.TreeGeneration, check.OpenedAt, check.Role, check.Looks, check.CurrentLookID())
		if err != nil {
			return err
		}
		if current == nil {
			return hold("the original look is no longer current")
		}
		start, err := record.FencedCheckStart(ctx, tx, r.project, issue.Key, row.ID)
		if err != nil {
			return err
		}
		var previous *record.CheckStartRound
		if start != nil {
			previous = start.RoundFence
		}
		fence := record.CheckStartRound{TreeGeneration: state.TreeGeneration}
		if previous != nil {
			if previous.TreeGeneration != state.TreeGeneration {
				return hold("the original tree generation moved")
			}
			fence = *previous
		}
		pod, read := rt.IssuePod(issue.Key)
		if !read {
			return hold("the runtime could not read the Pod")
		}
		var decided, clean bool
		if pod != "" {
			drift, err := rt.IssuePodDrift(ctx, issue.Key, pod, nil)
			switch {
			case err == nil:
				clean = len(drift) == 0
			case errors.Is(err, runtime.ErrPodGone):
				return hold("the read raced with the Pod going away")
			case errors.Is(err, runtime.ErrPodDecided):
				decided = true
			default:
				return err
			}
		}
		next, launch := record.RebindCheckStartRound(fence, pod, decided, clean)
		if !launch {
			return hold("the current Pod does not confirm this start's replacement")
		}
		if previous != nil && next == *previous {
			return nil
		}
		kept, err := record.PutCheckStartRound(ctx, tx, r.project, issue.Key, row.ID, row, r.now(), previous, next)
		if err != nil {
			return err
		}
		if !kept {
			return hold("the leased start changed before its fence was saved")
		}
		return nil
	})
}

func (r *outbox) replaceCheckedPod(ctx context.Context, row record.OutboxRow, value record.IssueSuspend) error {
	replacer, ok := r.supervisor.deps.Runtime.(runtime.CheckedIssuePodReplacer)
	if !ok {
		return nil
	}
	payload := record.IssueWorkspaceCheck{Tree: value.Tree, Generation: value.Generation, TreeGeneration: value.TreeGeneration,
		PodUID: value.PodUID, CheckReplacement: value.CheckReplacement}
	before := record.CheckStartRound{TreeGeneration: value.TreeGeneration}
	op := checkPodOperation(row.Issue, payload)
	_, err := replacer.ReplaceCheckedIssuePod(ctx, row.Issue, value.PodUID, op, func(ctx context.Context, mark func() error, replay bool) error {
		return store.TransactScoped(ctx, r.trees.Pool(), "replace a production check's pod", treelock.ForIssues(row.Issue), func(ctx context.Context, tx pgx.Tx) error {
			leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
			if err != nil || !leased {
				return err
			}
			holds, err := r.checkPodReplacementHolds(ctx, tx, row.Issue, payload, value.TurnStart, replay)
			if err != nil || !holds {
				return err
			}
			next := record.CheckStartRound{TreeGeneration: value.TreeGeneration, PodUID: value.PodUID, Operation: string(op)}
			kept, err := record.PutCheckStartRound(ctx, tx, r.project, row.Issue, value.CheckReplacement.StartRow, row, r.now(), &before, next)
			if err != nil || !kept {
				return err
			}
			return mark()
		})
	})
	return err
}

func liveFencedCheck(ctx context.Context, tx pgx.Tx, records record.Store, issueKey string, worker claim.Token,
	tree string, generation, treeGeneration uint64, openedAt time.Time, role claim.Role, look int, lookID string) (*record.ProductionCheck, error) {
	issue, err := records.Issue(ctx, tx, issueKey)
	if err != nil || issue == nil || issue.Tree != tree || issue.Generation != generation || record.VerificationParked(*issue) {
		return nil, err
	}
	root, err := records.Issue(ctx, tx, tree)
	if err != nil || root == nil || root.Tree != tree || root.Project != issue.Project || root.TreeRun() != treeGeneration {
		return nil, err
	}
	check, err := records.ProductionCheckAt(ctx, tx, issueKey, openedAt)
	if err != nil || !record.LookHolds(issue, check, role, supervise.CheckLook{Look: look, OpenedAt: openedAt}, lookID) {
		return nil, err
	}
	slot, named := worker.Slot()
	if !named || slot == "" || slot != check.FreshWorkerSlot() ||
		check.Project != issue.Project || check.Tree != tree || check.Generation != generation {
		return nil, nil
	}
	current, err := record.CheckWorker(ctx, records, tx, issueKey, issue.Project, *check)
	if err != nil || current != worker {
		return nil, err
	}
	return check, nil
}

type checkRoundSpecs struct {
	supervise.Specs
	pool    *store.Pool
	records record.Store
}

func (s checkRoundSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	startRow := c.LastStartRow
	if startRow == 0 || c.Role != claim.RoleTester && c.Role != claim.RoleImplementer {
		return s.Specs.SpawnSpec(ctx, c)
	}
	fence, err := store.ReadOnly(ctx, s.pool, "read the original production check start", func(ctx context.Context, tx pgx.Tx) (*runtime.RoundFence, error) {
		start, err := record.FencedCheckStart(ctx, tx, c.Project, c.Issue, startRow)
		if err != nil || start == nil {
			return nil, err
		}
		if start.Tree != c.Tree || start.Role != c.Role || start.Claim != "" && start.Claim != c.Token {
			return nil, supervise.ErrStartLeft
		}
		check, err := liveFencedCheck(ctx, tx, s.records, c.Issue, c.Token, start.Tree, start.Generation,
			start.RoundFence.TreeGeneration, start.CheckOpenedAt, start.Role, start.CheckLook, start.LookID)
		if err != nil {
			return nil, err
		}
		if check == nil {
			return nil, supervise.ErrStartLeft
		}
		return &runtime.RoundFence{PodUID: start.RoundFence.PodUID, Operation: runtime.RoundOperation(start.RoundFence.Operation)}, nil
	})
	if err != nil {
		if !errors.Is(err, supervise.ErrStartLeft) {
			err = errors.Join(err, supervise.ErrLaunchWaits)
		}
		return runtime.SpawnSpec{}, err
	}
	spec, err := s.Specs.SpawnSpec(ctx, c)
	spec.RoundFence = fence
	return spec, err
}

func (r *outbox) staleCheckRoundWait(ctx context.Context, issue string, start record.SuperviseRequest) error {
	if start.RoundFence == nil {
		return nil
	}
	rt, ok := r.supervisor.deps.Runtime.(checkRoundRuntime)
	if !ok {
		return checkPodRoundWait(issue, start.Role, "the runtime cannot reconcile the original Pod decision")
	}
	pod, read := rt.IssuePod(issue)
	if !read {
		return checkPodRoundWait(issue, start.Role, "the runtime could not read the Pod")
	}
	if pod == "" {
		return nil
	}
	_, err := rt.IssuePodDrift(ctx, issue, pod, nil)
	if errors.Is(err, runtime.ErrPodDecided) || errors.Is(err, runtime.ErrPodGone) {
		return checkPodRoundWait(issue, start.Role, "the original Pod decision has not been reconciled")
	}
	return err
}
