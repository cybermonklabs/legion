package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (q *taskIssueQueue) cutSnapshotStops(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	p := q.work.pool
	var pending []int64
	var err error
	stops := snapshot.Lifecycle.ExecutionStops(snapshot.Issue)
	if len(stops) == 0 {
		pending, err = store.ReadOnly(ctx, p, "read saved scope cuts", func(ctx context.Context, tx pgx.Tx) ([]int64, error) {
			return store.PendingTaskStopCuts(ctx, tx, snapshot.Issue)
		})
	} else {
		pending, err = q.captureSnapshotStops(ctx, snapshot, stops)
	}
	if err != nil {
		return err
	}
	var stopsErr error
	for _, event := range pending {
		if err := q.finishTaskStop(ctx, snapshot.Issue, event); err != nil {
			stopsErr = errors.Join(stopsErr, err)
		}
	}
	return stopsErr
}

func (q *taskIssueQueue) captureSnapshotStops(ctx context.Context, snapshot dispatch.WorkflowSnapshot, stops []*report.TaskLifecycleEvent) ([]int64, error) {
	local, err := q.readTaskIssue(ctx, "read the issue before recording its Stop", snapshot.Issue)
	if err != nil || local == nil {
		return nil, err
	}
	var pending []int64
	err = store.TransactScoped(ctx, q.work.pool, "record the original scopes of a Dispatch Stop", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for _, stop := range stops {
			if stop.Seq > snapshot.Revision || stop.CutBindings == nil && stop.Seq < local.ReadmittedSeq {
				continue
			}
			if err := store.CaptureTaskStopTargets(ctx, tx, q.work.projectID, snapshot.Issue, stop.ID, stop.Seq, stop.CutBindings); err != nil {
				return err
			}
		}
		var err error
		pending, err = store.PendingTaskStopCuts(ctx, tx, snapshot.Issue)
		return err
	})
	return pending, err
}

func (q *taskIssueQueue) finishTaskStop(ctx context.Context, issue string, event int64) error {
	p := q.work.pool
	scopes, err := store.ReadOnly(ctx, p, "read the exact scopes of the original Stop", func(ctx context.Context, tx pgx.Tx) ([]runtime.ExecutionScope, error) {
		return store.TaskStopScopes(ctx, tx, issue, event)
	})
	if err != nil {
		return err
	}
	var stopsErr error
	for _, scope := range scopes {
		if err := q.endStoppedScope(ctx, scope); err != nil {
			stopsErr = errors.Join(stopsErr, err)
		}
	}
	return errors.Join(stopsErr, store.TransactScoped(ctx, p, "settle the captured Dispatch Stop", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		complete, err := store.CompleteTaskStopCut(ctx, tx, issue, event)
		if err == nil && !complete {
			err = fmt.Errorf("Stop %d of %s still waits for exact execution evidence", event, issue)
		}
		return err
	}))
}

func (q *taskIssueQueue) endStoppedScope(ctx context.Context, scope runtime.ExecutionScope) error {
	supervisor := q.work.outbox.supervisor
	rt := supervisor.deps.Runtime
	if scope.Locator == nil {
		if m, ok := supervisor.Machine(scope.Claim); ok {
			m.CutStartShort(scope.Generation, "Dispatch stopped the claim's issue")
			if scope.StartBinding != "" {
				settled, err := m.SettleCutStart(ctx, scope.Generation, func(ctx context.Context, token claim.Token, generation uint64) error {
					return q.work.bootStore.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
						Claim: token, Generation: generation, StartBinding: scope.StartBinding,
						Kind: runtime.ScopeStartRefused, At: supervisor.deps.Clock.Now(),
					})
				})
				if settled || err != nil {
					return err
				}
			}
			if current := m.View().Claim; current.Generation == scope.Generation {
				scope.Locator = current.Locator
			}
		}
		if scope.Locator == nil {
			finder, ok := rt.(runtime.TaskProcessFinder)
			if !ok {
				return fmt.Errorf("the launcher cannot locate the stopped scope of %s generation %d", scope.Claim, scope.Generation)
			}
			loc, found, err := finder.FindTaskProcess(ctx, scope.Claim, scope.Generation)
			if err != nil {
				return err
			}
			if !found || loc.Claim != scope.Claim {
				return fmt.Errorf("no exact process evidence for stopped scope %s generation %d", scope.Claim, scope.Generation)
			}
			scope.Locator = &loc
		}
		if err := q.work.bootStore.RequestExecutionScopeStop(ctx, scope); err != nil {
			return err
		}
	}
	loc := *scope.Locator
	if err := loc.Validate(); err != nil || loc.Claim != scope.Claim {
		return fmt.Errorf("the locator does not name stopped scope %s generation %d: %v", scope.Claim, scope.Generation, err)
	}
	proof, found, err := q.work.bootStore.ReadExecutionScope(ctx, scope.Claim, scope.Generation)
	if err != nil {
		return err
	}
	if found && !proof.EndedAt.IsZero() {
		return nil
	}
	kind, err := readScopeEnd(ctx, rt, &loc, scope.Generation)
	if err != nil {
		return err
	}
	if kind == "" {
		var stopped error
		if stopper, ok := rt.(runtime.TaskScopeStopper); ok {
			stopped = stopper.StopTaskScope(ctx, loc, scope.Generation)
			if stopped == nil && loc.Tmux != nil {
				kind = runtime.ScopeLocalEnded
			}
		} else {
			stopped = rt.Stop(ctx, loc)
		}
		if kind == "" {
			kind, err = readScopeEnd(ctx, rt, &loc, scope.Generation)
			if err != nil || kind == "" {
				return errors.Join(stopped, err, fmt.Errorf("no exact end evidence for %s generation %d", scope.Claim, scope.Generation))
			}
		}
	}
	return q.work.bootStore.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
		Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding,
		Locator: scope.Locator, Kind: kind, At: supervisor.deps.Clock.Now(),
	})
}

func (w *workflowRuntime) taskStopCutPending(ctx context.Context, issue string) (bool, error) {
	return store.ReadOnly(ctx, w.pool, "read pending Dispatch Stops", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return store.TaskStopCutPending(ctx, tx, issue)
	})
}

func (w *workflowRuntime) taskTeamStartWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	life := snapshot.Lifecycle
	if life == nil {
		return false, nil
	}
	waiting := life.Holding != nil
	if !waiting {
		stops := life.ExecutionStops(snapshot.Issue)
		if len(stops) == 0 {
			return false, nil
		}
		ids := make([]int64, 0, len(stops))
		var legacySeq int64
		for _, stop := range stops {
			if stop.CutBindings == nil {
				legacySeq = max(legacySeq, stop.Seq)
			} else {
				ids = append(ids, stop.ID)
			}
		}
		var err error
		waiting, err = store.ReadOnly(ctx, w.pool, "read the exact Stop scopes before allowing a start", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return store.TaskStopBindingsWait(ctx, tx, snapshot.Issue, ids, legacySeq)
		})
		if err != nil {
			return false, err
		}
	}
	if waiting && w.taskIssues != nil {
		w.readTaskIssueAgain(snapshot.Issue)
	}
	return waiting, nil
}
