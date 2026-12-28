package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const readyReleaseTimeout = 30 * time.Second

func (w *workflowRuntime) messageMarked(token claim.Token, mark time.Time) {
	if r := w.outboxWake.Load(); r != nil {
		r.supervisor.post(token, supervise.MessageMarked{Claim: token, At: mark})
	}
}

func (w *workflowRuntime) bootRelaunches(token claim.Token) bool {
	r := w.outboxWake.Load()
	if r == nil || r.supervisor == nil {
		return false
	}
	machine, ok := r.supervisor.supervisedMachine(token)
	return ok && machine.BootRelaunchOwed()
}

func (w *workflowRuntime) terminal(c supervise.Claim, state supervise.ClaimState) {
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	f := terminalFact(c, state)
	if w.heldBack(f) {
		return
	}
	err := w.applyLive(ctx, f, func(ctx context.Context) error { return w.applyTerminal(ctx, c, state) })
	w.settleLive(ctx, terminalUnappliedLine, terminalFactFailedAlert, f, err)
}

func (w *workflowRuntime) terminalUnapplied(ctx context.Context, c supervise.Claim, state supervise.ClaimState, cause error) {
	w.factUnapplied(ctx, terminalUnappliedLine, terminalFactFailedAlert, terminalFact(c, state), cause)
}

func (w *workflowRuntime) claimDurableState(c supervise.Claim, state supervise.ClaimState) {
	if w.taskClaimObservation(c, state) {
		return
	}
	if state == supervise.StateWorking || state == supervise.StateFailed {
		w.releaseStopped.settled(c.Token)
	}
	if state == supervise.StateReady || state == supervise.StateFailed {
		w.terminal(c, state)
	}
}

func (w *workflowRuntime) applyTerminal(ctx context.Context, c supervise.Claim, state supervise.ClaimState) error {
	if c.Role == claim.RoleController {
		return nil
	}
	var fact intake.Fact
	switch state {
	case supervise.StateReady:
		ready := intake.ClaimReady{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Launch: c.Generation}
		if c.EndedWork.Tells() {
			ready.Relaunch = supervise.RelaunchSentence(c.EndedWork)
		}
		fact = ready
	case supervise.StateFailed:
		fact = intake.ClaimFailedOf(c, w.limits)
	default:
		return fmt.Errorf("claim %s has non-terminal workflow state %s", c.Token, state)
	}
	_, err := intake.ApplyFact(ctx, w.pool, terminalSource, terminalEventID(c, state), fact, w.handlers...)
	if err != nil {
		return fmt.Errorf("apply %s for %s: %w", state, c.Token, err)
	}
	return nil
}

const terminalSource = "supervise"

func terminalEventID(c supervise.Claim, state supervise.ClaimState) string {
	return fmt.Sprintf("supervise:%s:%d:%s", c.Token, c.Generation, state)
}

func (w *workflowRuntime) claimReady(c supervise.Claim) {
	if c.Role != claim.RoleArchitect {
		return
	}
	w.readied.add(c.Token)
}

func (w *workflowRuntime) taskConfirmed(ctx context.Context, c supervise.Claim) {
	if c.Pending != nil && c.Pending.TaskLaunch != nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	applying, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)
	defer cancel()
	fact := intake.TaskConfirmed{Issue: c.Issue, Role: c.Role, Generation: c.Generation}
	id, delivery := fmt.Sprintf("task-confirmed:%s:%d", c.Token, c.Generation), ""
	if p := c.Pending; p != nil {
		id, delivery = fmt.Sprintf("task-confirmed:%s:%s", c.Token, p.ID), p.ID
	}
	_, err := intake.ApplyFact(applying, w.pool, "supervise", id, fact, w.handlers...)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return
		}
		w.log.Warn("apply the confirmation of a task", "claim", c.Token, "error", err)
	}
	if w.taskConfirmedApplied != nil {
		w.taskConfirmedApplied(c.Token, delivery, err)
	}
}

type ownerToldStore struct {
	supervise.Store
	st      *store.Store
	records record.Store
}

func recordingOwnerTold(st *store.Store, records record.Store) supervise.Store {
	return ownerToldStore{Store: st, st: st, records: records}
}

func (s ownerToldStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if d.OwnerStep == nil || d.ConfirmedAt.IsZero() {
		return s.Store.PutClaimAndDelivery(ctx, c, d)
	}
	var over bool
	err := store.Transact(ctx, s.st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if over, err = s.st.PutClaimAndDeliveryTx(ctx, tx, c, d); err != nil {
			return err
		}
		return markOwnerToldTx(ctx, tx, s.records, c, d)
	})
	if err != nil {
		return false, err
	}
	return over, nil
}

func markOwnerToldTx(ctx context.Context, tx pgx.Tx, records record.Store, c supervise.Claim, d supervise.Delivery) error {
	if d.OwnerStep == nil || d.ConfirmedAt.IsZero() {
		return nil
	}
	mark, ok := ownerToldMark(c, c.Session)
	if !ok {
		return nil
	}
	run, found, err := records.RunOfNotice(ctx, tx, c.Issue, record.NoticeStep(*d.OwnerStep))
	if err != nil || !found {
		return err
	}
	return records.MarkOwnerStepTold(ctx, tx, run.Ref, mark)
}

func (w *workflowRuntime) sessionLost(c supervise.Claim, cause supervise.SessionLoss, detail string) {
	w.applySessionFact(c, fmt.Sprintf("session-lost:%s:%s", c.Token, c.Abandoned.Session),
		intake.SessionLost{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Detail: detail, Cause: cause, Session: c.Abandoned.Session},
		"apply a claim's lost session", false)
}

func (w *workflowRuntime) sessionStoreFault(c supervise.Claim, detail string) {
	w.applySessionFact(c, fmt.Sprintf("session-store-fault:%s:%d", c.Token, time.Now().UnixNano()),
		intake.SessionStoreFault{Issue: c.Issue, Role: c.Role, Detail: detail}, "apply a session store fault", false)
}

func (w *workflowRuntime) claimWriteRefused(r supervise.WriteRefusal) {
	c := r.Claim
	w.applySessionFact(c, fmt.Sprintf("claim-write-refused:%s:%d:%s:%s", c.Token, c.Generation, r.SQLState, r.Constraint),
		intake.ClaimWriteRefused{Issue: c.Issue, Role: c.Role, Tree: c.Tree, Store: r.Store, Stored: r.Stored, Refused: c.State,
			Generation: c.Generation, SQLState: r.SQLState, Constraint: r.Constraint},
		"apply a claim write the store refused", true)
}

func (w *workflowRuntime) applySessionFact(c supervise.Claim, id string, fact intake.Fact, what string, repeats bool) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if repeats {
			if applied, err := intake.Applied(ctx, w.pool, "supervise", []string{id}); err == nil && applied[id] {
				return
			}
		}
		if _, err := intake.ApplyFact(ctx, w.pool, "supervise", id, fact, w.handlers...); err != nil {
			w.log.Warn(what, "claim", c.Token, "error", err)
		}
	}()
}

func (w *workflowRuntime) providerErrorRunReached(c supervise.Claim, reason string) {
	if c.Issue == "" || claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		return
	}
	notice := record.Notice{Kind: record.ProviderErrorsNotice, Role: c.Role, Reason: reason}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			row, err := record.NewOutboxRow(c.Issue, notice, time.Now().UTC())
			if err != nil {
				return err
			}
			return w.records.Enqueue(ctx, tx, row)
		}); err != nil {
			w.log.Warn("queue the provider-errors notice of a run of provider errors", "claim", c.Token, "error", err)
		}
	}()
}

func (w *workflowRuntime) architectRetrying(c supervise.Claim, cause supervise.FailureCause, detail string) {
	fact := intake.ClaimFailedOf(c, w.limits)
	fact.Cause, fact.Reason, fact.Retrying = cause, detail, true
	w.applySessionFact(c, fmt.Sprintf("supervise:%s:%d:retrying", c.Token, c.Generation), fact,
		"apply the repeated failure of an architect the daemon starts again", true)
}

func (w *workflowRuntime) exitAwaits(ctx context.Context, c supervise.Claim) (bool, error) {
	awaits := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil || issue.AwaitingPerson() || issue.WaitsOnChildren() {
			return err
		}
		runs, err := w.records.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		if slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
			return !workflow.WorksItsRolesStep(c, *issue, step, runs)
		}) {
			return nil
		}
		for _, run := range runs {
			if run.Wait == nil || run.Wait.EndedAt != nil {
				continue
			}
			ended, err := record.WaitEndCause(ctx, w.records, tx, *issue, run)
			if err != nil || ended == "" {
				return err
			}
		}
		awaits = false
		return nil
	}); err != nil {
		return false, fmt.Errorf("read %s for a request, ask or wait its architect's exit leaves open: %w", c.Issue, err)
	}
	return awaits, nil
}

func (s *supervision) promptAnswersReached(ctx context.Context, c supervise.Claim, reason string) (bool, error) {
	if c.Issue == "" || s.plan.enqueue == nil {
		s.log.Warn("supervise: a pending task keeps failing with an answer, and this daemon has no owner of its issue to tell",
			"claim", c.Token, "issue", c.Issue, "reason", reason)
		return false, nil
	}
	written, err := s.plan.enqueue(ctx, c.Issue, record.Notice{Kind: stallBackstopNotice, Role: c.Role, Reason: reason})
	if err == nil && !written {
		s.log.Warn("supervise: a pending task of a claim of another project's issue keeps failing with an answer; no owner is told",
			"claim", c.Token, "issue", c.Issue, "reason", reason)
	}
	return written, err
}

func (w *workflowRuntime) releaseReadied(ctx context.Context) {
	for {
		architects, ok := w.readied.take(ctx)
		if !ok {
			return
		}
		if len(architects) == 0 {
			continue
		}
		release, cancel := context.WithTimeout(ctx, readyReleaseTimeout)
		err := w.outbox.releaseWaiting(release, architects...)
		cancel()
		if err != nil && ctx.Err() == nil {
			w.log.Error("release the notices waiting for ready architects", "architects", architects, "error", err)
		}
	}
}
