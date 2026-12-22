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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The descriptor uses this successful result to tell the lane not to finish
// the leased row twice. Its mark, follow-up and row have already committed.
var errRecoverySettled = errors.New("the recovery settled its leased row")

type recoveryRun struct {
	row   record.OutboxRow
	ref   record.RecoveryRef
	token claim.Token
	role  claim.Role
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
	return r.runRecovery(ctx, effects, recoveryRun{row: row, ref: *payload.Recovery, token: token, role: payload.Role})
}

func (r *outbox) runRecovery(ctx context.Context, effects *api.Recoveries, run recoveryRun) error {
	var mark record.RecoveryMark
	var c supervise.Claim
	var guard string
	var found bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mark, found, err = r.records.RecoveryMark(ctx, tx, run.token, run.ref.Case)
		if err != nil || !found {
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
	if mark.Outcome == record.RecoveryActing && c.Generation > mark.ActingLaunch {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRan, "", false, ended)
	}
	if guard != "" {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRefused, guard, true, ended)
	}
	if (run.ref.Case == record.RecoveryClaimUnreachable || run.ref.Case == record.RecoveryFailedWorker) && supervise.SaidReady(c.State) {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRan, "another path started the claim", false, ended)
	}

	activeStep, op := mark.Step, mark.Op
	var changedGuard string
	options := api.RecoveryOptions{BeforeAct: func(ctx context.Context, current supervise.Claim) error {
		err := store.TransactScoped(ctx, r.pool, "record the start of a claim recovery", treelock.ForIssueIfRecorded(run.row.Issue),
			func(ctx context.Context, tx pgx.Tx) error {
				held, err := r.records.OutboxLeased(ctx, tx, run.row.ID, run.row.LeaseToken)
				if err != nil {
					return err
				}
				if !held {
					return record.ErrOutboxLeaseLost
				}
				stored, stopped, err := r.recoveryGuard(ctx, tx, run)
				if err != nil {
					return err
				}
				if stopped != "" {
					changedGuard = stopped
					return errors.New(stopped)
				}
				if stored.Generation != current.Generation || stored.GivenEntry != current.GivenEntry {
					return errors.New("the recorded claim moved before the recovery acted")
				}
				if activeStep != mark.Step {
					return r.records.StartFallback(ctx, tx, run.token, run.ref.Case, mark.Step, activeStep, current.Generation)
				}
				return r.records.StartRecovery(ctx, tx, run.token, run.ref.Case, activeStep, current.Generation)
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
		if run.ref.Case == record.RecoveryFailedWorker && reason != "" {
			ran = false
		}
	}
	if changedGuard != "" {
		return r.finishRecovery(ctx, run, c, mark, record.RecoveryRefused, changedGuard, true, ended)
	}
	if refusal != nil {
		switch {
		case refusal.Status == http.StatusServiceUnavailable, refusal.Code == "PROJECT_PAUSED",
			refusal.Code == "CLAIM_UNSETTLED" && api.ClaimWordOf(c.State) == api.ClaimStarting && run.ref.Case != record.RecoveryProviderErrors:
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
	return mark.Step == run.ref.Step || mark.Outcome == record.RecoveryActing && run.ref.Step == 1 && mark.Step == 2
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
	if !found || c.Issue != issue.Key || c.Role != run.role {
		return supervise.Claim{}, "the claim no longer belongs to the issue and role", nil
	}
	if run.ref.Case == record.RecoveryFailedWorker {
		active, found, err := r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, c.Token)
		if err != nil {
			return supervise.Claim{}, "", err
		}
		failed := intake.ClaimFailedOf(c, r.supervisor.deps.Limits)
		if !found || active.Mark != record.RunOpen || active.Role != run.role ||
			(failed.Run != 0 && failed.Run != active.Ref.Generation()) ||
			(failed.Entry != 0 && failed.Entry != active.Entry.Entry) {
			return c, "the claim no longer works the failed step's entry", nil
		}
	}
	return c, "", nil
}

func (r *outbox) recoveryHold(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	members, err := r.records.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return "", err
	}
	hold := record.RecoveryHeld(issue, members, record.RecoveryStops{})
	if hold.MissingRoot != "" && r.recoveryRootMissing != nil {
		r.recoveryRootMissing(issue.Key, hold.MissingRoot)
	}
	return hold.Reason, nil
}

// A daemon-owned phase restart carries its provenance to the ordinary start
// lane. Read the same actual stop predicate again, not a legacy root linger.
func (r *outbox) recoveryRestartBlocked(ctx context.Context, key string) (string, error) {
	var why string
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if issue == nil || record.OutOfWorkflow(issue.Status) {
				why = "its issue has left the workflow"
				return nil
			}
			why, err = r.recoveryHold(ctx, tx, *issue)
			return err
		})
	return why, err
}

// finishRecovery settles the mark, the follow-up and the leased row together.
// The failure fact, if any, takes the composition lock before any recovery
// mark or lease write. A refused core decision or lost lease rolls back all of it.
func (r *outbox) finishRecovery(ctx context.Context, run recoveryRun, failed supervise.Claim, endedStep record.RecoveryMark,
	outcome record.RecoveryOutcome, refusal string, guard bool, ended time.Time) error {
	return r.settling(ctx, func(ctx context.Context, tx pgx.Tx) error {
		mark, found, err := r.records.RecoveryMark(ctx, tx, run.token, run.ref.Case)
		if err != nil {
			return err
		}
		if !found || !recoveryOwnsStep(run, mark) {
			return record.ErrOutboxLeaseLost
		}
		last := endedStep.Step == len(record.RecoveryLadder(run.ref.Case))
		if !guard && last && outcome == record.RecoveryRefused && run.ref.Case == record.RecoveryFailedWorker {
			fact := intake.RecoveryRefused{Failed: intake.ClaimFailedOf(failed, r.supervisor.deps.Limits), Refusal: refusal}
			result, err := intake.ApplyHandlers(ctx, tx, fact, r.handlers)
			if err != nil {
				return err
			}
			if result.Refusal != nil {
				return fmt.Errorf("settle the refused recovery of %s: %+v", run.token, result.Refusal)
			}
		}
		if err := r.records.EndRecovery(ctx, tx, run.token, run.ref.Case, mark.Step, endedStep.Step, endedStep.Op, outcome, refusal, ended); err != nil {
			return err
		}
		if err := r.followRecovery(ctx, tx, run, failed, endedStep, outcome, refusal, guard, last, ended); err != nil {
			return err
		}
		return r.records.FinishLeasedOutbox(ctx, tx, run.row.ID, run.row.LeaseToken)
	})
}

func (r *outbox) followRecovery(ctx context.Context, tx pgx.Tx, run recoveryRun, c supervise.Claim, mark record.RecoveryMark,
	outcome record.RecoveryOutcome, refusal string, guard, last bool, ended time.Time) error {
	if guard || last && outcome == record.RecoveryRefused && run.ref.Case == record.RecoveryFailedWorker {
		_, err := r.records.SpendRecovery(ctx, tx, run.token, run.ref.Case, ended)
		return err
	}
	if outcome != record.RecoveryRefused && run.ref.Case != record.RecoveryProviderErrors {
		return nil
	}
	issue, err := r.records.Issue(ctx, tx, run.row.Issue)
	if err != nil || issue == nil {
		return err
	}
	if run.ref.Case == record.RecoveryProviderErrors && mark.Step == 1 {
		// A turn can fail while compaction is acting. Its report would have
		// observed the acting mark, so the finish hands on that turn itself.
		current, found, err := r.supervisor.store.ClaimOfProjectTx(ctx, tx, r.project, run.token)
		if err != nil || !found {
			return err
		}
		if current.ProviderErrorAt.After(ended) && !current.CleanTurnAt.After(ended) {
			return record.EnqueueRecovery(ctx, tx, r.records, *issue, run.token, run.role, run.ref.Case, 2, 0, r.coreTime())
		}
		return nil
	}
	if !last || outcome != record.RecoveryRefused {
		return nil
	}
	if run.ref.Case == record.RecoveryProviderErrors {
		mark.Refusal = refusal
		return r.spendProviderRecovery(ctx, tx, *issue, c, providerRecoveryReason("The claim's turns ended in provider errors", mark), ended)
	}
	return r.tellRefusedArchitectRecovery(ctx, tx, *issue, run.token, record.RecoveryRef{Case: run.ref.Case, Step: mark.Step}, refusal, ended)
}
