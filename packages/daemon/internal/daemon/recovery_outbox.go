package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The descriptor uses this successful result to tell the lane not to finish
// the leased row twice. Its mark, follow-up and row have already committed.
var errRecoverySettled = errors.New("the recovery settled its leased row")

type recoveryRun struct {
	row     record.OutboxRow
	payload record.SuperviseRequest
	token   claim.Token
}

func (r *outbox) recovery(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) error {
	effects := r.recoveries.Load()
	if effects == nil {
		return routineWaiting{err: wait.Errorf("the daemon's recovery effects are not built yet")}
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return err
	}
	return r.runRecovery(ctx, effects, recoveryRun{row: row, payload: payload, token: token})
}

func (r *outbox) runRecovery(ctx context.Context, effects *api.Recoveries, run recoveryRun) error {
	ref := run.payload.Recovery
	var mark record.RecoveryMark
	var c supervise.Claim
	var guard string
	var found bool
	err := store.TransactScopedReadOnly(ctx, r.pool, "read the scope of a claim recovery", treelock.ForIssueIfRecorded(run.row.Issue),
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			mark, found, err = r.records.RecoveryMark(ctx, tx, run.token, ref.Case)
			if err != nil || !found || !recoveryOwnsStep(run, mark) || mark.RestartRow != 0 {
				return err
			}
			c, guard, err = r.recoveryGuard(ctx, tx, run)
			return err
		})
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("recovery row %d has no mark for %s", run.row.ID, run.token)
	}
	if !recoveryOwnsStep(run, mark) {
		// Do not take an effect for a row whose mark already advanced.
		return r.finish(ctx, run.row)
	}
	ended := r.coreTime()
	if mark.RestartRow != 0 {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRan, "", false, ended)
	}
	if guard != "" {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRefused, guard, true, ended)
	}
	if mark.Outcome == record.RecoveryActing && c.Generation > mark.ActingLaunch {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRan, "", false, ended)
	}
	if (ref.Case == record.RecoveryClaimUnreachable || ref.Case == record.RecoveryFailedWorker) && supervise.SaidReady(c.State) {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRan, "another path started the claim", false, ended)
	}
	if ref.Case == record.RecoveryFailedWorker && (c.Generation != ref.FailedLaunch || !supervise.RunsNothingState(c.State)) {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRefused, "the failed claim's launch moved", true, ended)
	}

	activeStep, op := mark.Step, mark.Op
	options := api.RecoveryOptions{BeforeAct: func(ctx context.Context, current supervise.Claim) error {
		if pg.CommitScoped(ctx) {
			return errors.New("cannot record a claim recovery inside an open transaction")
		}
		if current.Token != run.token || current.Issue != c.Issue || current.Tree != c.Tree ||
			current.Role != c.Role || current.Generation != c.Generation ||
			ref.Case == record.RecoveryFailedWorker && current.Generation != ref.FailedLaunch {
			return errors.New("the claim or its launch moved before the recovery acted")
		}
		// The machine holds its decision lock: use the claim writer's leaf transaction,
		// never a workflow scope. The workflow guard was read before entering the machine.
		err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			state, found, err := record.LockRecoveryClaim(ctx, tx, run.token, r.project, run.row.Issue, current.Tree, current.Role, current.Generation)
			if err != nil {
				return err
			}
			if !found || ref.Case == record.RecoveryFailedWorker && !supervise.RunsNothingState(state) {
				return errors.New("the recorded claim or its launch moved before the recovery acted")
			}
			if ref.Case == record.RecoveryClaimUnreachable && supervise.SaidReady(state) {
				return errors.New("another path started the claim before the recovery acted")
			}
			currentMark, found, err := r.records.RecoveryMark(ctx, tx, run.token, ref.Case)
			if err != nil {
				return err
			}
			if !found || !recoveryOwnsStep(run, currentMark) || currentMark.Step != mark.Step {
				return record.ErrOutboxLeaseLost
			}
			leased, err := r.records.OutboxLeased(ctx, tx, run.row.ID, run.row.LeaseToken)
			if err != nil {
				return err
			}
			if !leased {
				return record.ErrOutboxLeaseLost
			}
			if activeStep != mark.Step {
				return r.records.StartFallback(ctx, tx, run.token, ref.Case, mark.Step, activeStep, current.Generation)
			}
			return r.records.StartRecovery(ctx, tx, run.token, ref.Case, activeStep, current.Generation)
		})
		if err == nil {
			mark.Step, mark.Op = activeStep, op
		}
		return err
	}}

	var refusal *api.Refusal
	var reason string
	var ran bool
	if op == "compact" {
		var response api.CompactResponse
		response, refusal = effects.Compact(ctx, run.token, supervise.AskedByDaemon, options)
		ran, reason = response.Compacted, response.Reason
		if refusal != nil && (refusal.Code == "CLAIM_NOT_RUNNING" || refusal.Code == "CLAIM_NOT_ON_OMP") {
			activeStep, op = activeStep+1, "fresh_session"
		}
	}
	if op == "fresh_session" {
		var response api.FreshSessionResponse
		response, ran, refusal = effects.FreshSession(ctx, run.token, supervise.AskedByDaemon, options)
		reason = response.PhaseNotRestarted
		if ref.Case == record.RecoveryFailedWorker && reason != "" {
			ran = false
		}
	}
	if refusal != nil {
		switch {
		case refusal.Status == http.StatusServiceUnavailable, refusal.Code == "PROJECT_PAUSED",
			refusal.Code == "CLAIM_UNSETTLED" && api.ClaimWordOf(c.State) == api.ClaimStarting && ref.Case != record.RecoveryProviderErrors:
			return routineWaiting{err: wait.Errorf("recovery of %s waits: %s", run.token, refusal.Message)}
		case refusal.Code == "RECOVERY_MARK_UNWRITTEN":
			return fmt.Errorf("record recovery of %s before it acts: %s", run.token, refusal.Message)
		}
		ran, reason = false, cmp.Or(refusal.Code, refusal.Message)
	}
	if ran {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRan, "", false, ended)
	}
	// Only the fallback refused before BeforeAct can end a different step than
	// the mark held. Its finish records the rung that actually refused.
	mark.Step, mark.Op = activeStep, op
	return r.finishRecovery(ctx, run, c, mark, record.RecoveryRefused, cmp.Or(reason, "the recovery did not restart the claim"), false, ended)
}

func recoveryOwnsStep(run recoveryRun, mark record.RecoveryMark) bool {
	if mark.Outcome != record.RecoveryActing && mark.Outcome != record.RecoveryQueued {
		return false
	}
	ref := run.payload.Recovery
	if ref.Case == record.RecoveryFailedWorker && (ref.FailedLaunch == 0 || mark.FailedLaunch != ref.FailedLaunch || mark.Op != run.payload.Op) {
		return false
	}
	return mark.Step == ref.Step || mark.Outcome == record.RecoveryActing && ref.Step == 1 && mark.Step == 2
}

// recoveryGuard reads only the database. The scope of the write that calls it
// may hold the workflow barrier while the claim's machine is writing its own
// record, so acquiring the machine here would reverse the lock order.
func (r *outbox) recoveryGuard(ctx context.Context, tx pgx.Tx, run recoveryRun) (supervise.Claim, string, error) {
	issue, err := r.records.Issue(ctx, tx, run.row.Issue)
	if err != nil {
		return supervise.Claim{}, "", err
	}
	if issue == nil {
		return supervise.Claim{}, "the issue is no longer recorded", nil
	}
	if why, err := r.recoveryHold(ctx, tx, *issue); err != nil || why != "" {
		return supervise.Claim{}, why, err
	}
	if r.supervisor.store == nil {
		return supervise.Claim{}, "", errors.New("claim recovery requires the claim record store")
	}
	c, found, err := r.supervisor.store.ClaimOfProjectTx(ctx, tx, r.project, run.token)
	if err != nil {
		return supervise.Claim{}, "", err
	}
	if !found || c.Issue != issue.Key || c.Role != run.payload.Role {
		return supervise.Claim{}, "the claim no longer belongs to the issue and role", nil
	}
	if ref := run.payload.Recovery; ref.Case == record.RecoveryFailedWorker {
		if run.payload.Claim != run.token || run.payload.Entry <= 0 {
			return c, "the recovery does not name the exact failed claim and entry", nil
		}
		if issue.Generation != run.payload.Generation || issue.Tree != run.payload.Tree || c.Tree != issue.Tree ||
			c.Generation < ref.FailedLaunch {
			return c, "the issue or claim no longer belongs to the failed worker's generation and tree", nil
		}
		_, found, err := workflow.RecoveryWorkerRun(ctx, tx, r.records, *issue, run.token, run.payload.Role, &run.payload.PlanTask, run.payload.Entry)
		if err != nil {
			return supervise.Claim{}, "", err
		}
		if !found {
			return c, "the claim no longer works the failed step's entry", nil
		}
	}
	return c, "", nil
}

func (r *outbox) recoveryHold(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	return readRecoveryHold(ctx, tx, r.records, issue, r.recoveryStops, r.recoveryRootMissing)
}

func readRecoveryHold(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, stops record.RecoveryStops, logMissing func(string, string)) (string, error) {
	members, err := records.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return "", err
	}
	hold := record.RecoveryHeld(issue, members, stops)
	if hold.MissingRoot != "" && logMissing != nil {
		logMissing(issue.Key, hold.MissingRoot)
	}
	return hold.Reason, nil
}

// startExecutionFence rechecks the leased row before it can record a start.
// Recovery alone can settle a new linger with a workflow failure decision.
func (r *outbox) startExecutionFence(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (string, error) {
	var why string
	var gate record.StartLeaseGate
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			var err error
			gate, err = record.ReadStartLeaseGate(ctx, tx, row, payload.RecoveryRestart)
			if err != nil || !payload.RecoveryRestart {
				return err
			}
			issue, err := r.records.Issue(ctx, tx, row.Issue)
			if err != nil {
				return err
			}
			if issue == nil || !record.InWorkflow(*issue) {
				why = "its issue has left the workflow"
				return nil
			}
			why, err = r.recoveryHold(ctx, tx, *issue)
			if err != nil || why != "" {
				return err
			}
			lifecycle, found, err := r.records.TreeLifecycle(ctx, tx, r.project, issue.Tree)
			if err == nil && found && !lifecycle.OpenUnderWorkflow() {
				why = "its tree lifecycle no longer belongs to the workflow"
			}
			return err
		})
	if err != nil || why != "" {
		return why, err
	}
	if !gate.Current {
		return "its recovery no longer owns that launch and entry", nil
	}
	if gate.Paused {
		return "", routineWaiting{err: wait.Errorf("the project's pause holds recovery start row %d", row.ID)}
	}
	if payload.RecoveryRestart {
		handled, err := r.refuseLingeringRecoveryRestart(ctx, row, payload)
		if err != nil {
			return "", err
		}
		if handled {
			return "", errRecoverySettled
		}
	}
	if gate.WaitsForSlot {
		return "", routineWaiting{err: wait.Errorf("start row %d waits for its admission slot", row.ID)}
	}
	return "", nil
}

// finishRecovery settles the mark, the follow-up and the leased row together.
// The failure fact, if any, takes the composition lock before any recovery
// mark or lease write. A refused core decision or lost lease rolls back all of it.
func (r *outbox) finishRecovery(ctx context.Context, run recoveryRun, failed supervise.Claim, endedStep record.RecoveryMark,
	outcome record.RecoveryOutcome, refusal string, guard bool, ended time.Time) error {
	return r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ref := run.payload.Recovery
		last := endedStep.Step == len(record.RecoveryLadder(ref.Case))
		mark, found, err := r.records.RecoveryMark(ctx, tx, run.token, ref.Case)
		if err != nil {
			return err
		}
		if found && mark.RestartRow != 0 && mark.FailedLaunch == ref.FailedLaunch {
			// RestartPhase already committed the typed start. A wait for its
			// admission slot is not a refusal; the start row now owns the decision.
			if mark.Outcome == record.RecoverySpent {
				return r.records.FinishLeasedOutbox(ctx, tx, run.row.ID, run.row.LeaseToken)
			}
			outcome, refusal, guard = record.RecoveryRan, "", false
		}
		finish := func(ctx context.Context, tx pgx.Tx) error {
			if !found || !recoveryOwnsStep(run, mark) {
				return record.ErrOutboxLeaseLost
			}
			if err := r.records.EndRecovery(ctx, tx, run.token, ref.Case, mark.Step, endedStep.Step, endedStep.Op, outcome, refusal, ended); err != nil {
				return err
			}
			if err := r.followRecovery(ctx, tx, run, failed, endedStep, outcome, refusal, guard, last, ended); err != nil {
				return err
			}
			return r.records.FinishLeasedOutbox(ctx, tx, run.row.ID, run.row.LeaseToken)
		}
		if guard || !last || outcome != record.RecoveryRefused || ref.Case != record.RecoveryFailedWorker {
			return finish(ctx, tx)
		}
		if failed.Token != run.token || failed.Token != run.payload.Claim || failed.Generation != ref.FailedLaunch ||
			failed.Issue != run.row.Issue || failed.Role != run.payload.Role {
			return fmt.Errorf("settle the refused recovery of %s: no exact live failed worker in the refusal snapshot", run.token)
		}
		return applyRecoveryRefusal(ctx, tx, r.handlers, r.supervisor.deps.Limits, failed,
			run.payload.Tree, run.payload.PlanTask, run.payload.Generation, run.payload.Entry, refusal, finish)
	})
}

// refuseLingeringRecoveryRestart handles a leased fresh start whose phase restart
// was accepted before its root began to linger. The admission pass uses the same
// completion for a start that has not yet obtained a lease.
func (r *outbox) refuseLingeringRecoveryRestart(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (bool, error) {
	if !payload.RecoveryRestart {
		return false, nil
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return false, err
	}
	if r.refuseLingeringRecoveryRestartIn == nil {
		return false, errors.New("cannot settle a recovery restart without its workflow")
	}
	start := record.OwedStart{ID: row.ID, LeaseToken: row.LeaseToken, Issue: row.Issue, Claim: token,
		Role: payload.Role, Phase: payload.Phase, Tree: payload.Tree, Generation: payload.Generation,
		PlanTask: payload.PlanTask, Entry: payload.Entry, RecoveryRestart: true, OwedEffect: payload.OwedEffect}
	var handled bool
	err = r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		handled, err = r.refuseLingeringRecoveryRestartIn(ctx, tx, start)
		if err != nil || !handled {
			return err
		}
		return r.engine.OwedStartFinished(ctx, tx, start)
	})
	return handled, err
}

// Only linger makes this a refused recovery. If the issue really stopped, or
// the start no longer owns its issue and launch, the usual stale-start fences
// drop it without applying a fact to work that has replaced it.
func (w *workflowRuntime) refuseLingeringRestart(ctx context.Context, tx pgx.Tx, start record.OwedStart, limits supervise.Limits) (bool, error) {
	lingers, err := record.TreeLingers(ctx, w.records, tx, start.Tree)
	if err != nil || !lingers {
		return false, err
	}
	issue, err := w.records.Issue(ctx, tx, start.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	if issue.Tree != start.Tree || issue.Generation != start.Generation {
		return false, nil
	}
	if why, err := readRecoveryHold(ctx, tx, w.records, *issue, w.recoveryStops, w.recoveryRootMissing); err != nil || why != "" {
		return false, err
	}
	if w.bootStore == nil {
		return false, errors.New("cannot read the failed claim of a daemon recovery restart")
	}
	mark, found, err := w.records.RecoveryMark(ctx, tx, start.Claim, record.RecoveryFailedWorker)
	if err != nil {
		return false, err
	}
	if !found || mark.RestartRow != start.ID ||
		mark.Outcome != record.RecoveryActing && mark.Outcome != record.RecoveryRan {
		return false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	failed, found, err := w.bootStore.ClaimOfProjectTx(ctx, tx, project, start.Claim)
	if err != nil || !found {
		return false, err
	}
	if failed.Generation != mark.FailedLaunch || failed.Tree != start.Tree || failed.Issue != start.Issue ||
		failed.Role != start.Role || !supervise.RunsNothingState(failed.State) {
		return false, nil
	}
	if _, live, err := workflow.RecoveryWorkerRun(ctx, tx, w.records, *issue, failed.Token, start.Role, &start.PlanTask, start.Entry); err != nil || !live {
		return false, err
	}
	const refusal = "the tree's root lingers before the replacement process could start"
	err = applyRecoveryRefusal(ctx, tx, w.handlers, limits, failed, start.Tree, start.PlanTask, start.Generation, start.Entry, refusal,
		func(ctx context.Context, tx pgx.Tx) error {
			spent, err := w.records.RefuseRecoveryRestart(ctx, tx, start.Claim, failed.Generation, start.ID, refusal, w.engine.Now())
			if err != nil {
				return err
			}
			if !spent {
				return fmt.Errorf("refuse recovery start row %d: its mark no longer belongs to launch %d", start.ID, failed.Generation)
			}
			return w.records.FinishLeasedOutbox(ctx, tx, start.ID, start.LeaseToken)
		})
	return err == nil, err
}

func applyRecoveryRefusal(ctx context.Context, tx pgx.Tx, handlers []intake.Handler, limits supervise.Limits,
	failed supervise.Claim, tree, planTask string, run uint64, entry int64, refusal string, finish func(context.Context, pgx.Tx) error) error {
	failure := intake.ClaimFailedOf(failed, limits)
	failure.Claim, failure.Run, failure.Entry = failed.Token, run, entry
	completed := false
	fact := intake.RecoveryRefused{Failed: failure, Refusal: refusal, Tree: tree, QueuedPlanTask: planTask,
		Complete: func(ctx context.Context, tx pgx.Tx) error {
			if err := finish(ctx, tx); err != nil {
				return err
			}
			completed = true
			return nil
		}}
	result, err := intake.ApplyHandlers(ctx, tx, fact, handlers)
	if err != nil {
		return err
	}
	if result.Refusal != nil {
		return fmt.Errorf("settle the refused recovery of %s: %+v", failed.Token, result.Refusal)
	}
	if !completed {
		return fmt.Errorf("the workflow did not settle the refused recovery of %s", failed.Token)
	}
	return nil
}

func (r *outbox) followRecovery(ctx context.Context, tx pgx.Tx, run recoveryRun, c supervise.Claim, mark record.RecoveryMark,
	outcome record.RecoveryOutcome, refusal string, guard, last bool, ended time.Time) error {
	ref := run.payload.Recovery
	if guard || last && outcome == record.RecoveryRefused && ref.Case == record.RecoveryFailedWorker {
		spent, err := r.records.SpendRecovery(ctx, tx, run.token, ref.Case, ended)
		if err != nil {
			return err
		}
		if !spent {
			return fmt.Errorf("the recovery of %s could not spend its finished step", run.token)
		}
		return nil
	}
	if outcome != record.RecoveryRefused && ref.Case != record.RecoveryProviderErrors {
		return nil
	}
	issue, err := r.records.Issue(ctx, tx, run.row.Issue)
	if err != nil || issue == nil {
		return err
	}
	if ref.Case == record.RecoveryProviderErrors && mark.Step == 1 {
		// A turn can fail while compaction is acting. Its report would have
		// observed the acting mark, so the finish hands on that turn itself.
		current, found, err := r.supervisor.store.ClaimOfProjectTx(ctx, tx, r.project, run.token)
		if err != nil || !found {
			return err
		}
		if current.ProviderErrorAt.After(ended) && !current.CleanTurnAt.After(ended) {
			return record.EnqueueRecovery(ctx, tx, r.records, *issue, run.token, run.payload.Role, ref.Case, 2, 0, r.coreTime())
		}
		return nil
	}
	if !last || outcome != record.RecoveryRefused {
		return nil
	}
	if ref.Case == record.RecoveryProviderErrors {
		mark.Refusal = refusal
		return r.spendProviderRecovery(ctx, tx, *issue, c, providerRecoveryReason("The claim's turns ended in provider errors", mark), ended)
	}
	return r.tellRefusedArchitectRecovery(ctx, tx, *issue, run.token, record.RecoveryRef{Case: ref.Case, Step: mark.Step}, refusal, ended)
}
