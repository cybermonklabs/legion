package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const readyReleaseTimeout = 30 * time.Second

func (w *workflowRuntime) messageMarked(token claim.Token, mark time.Time) {
	if r := w.outboxWake.Load(); r != nil {
		r.supervisor.post(token, supervise.MessageMarked{Claim: token, At: mark})
	}
}

func (w *workflowRuntime) terminal(c supervise.Claim, state supervise.ClaimState) {
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	if err := w.applyTerminal(ctx, c, state); err != nil {
		w.log.Error("apply supervision terminal fact", "claim", c.Token, "state", state, "error", err)
		select {
		case w.failed <- err:
		default:
		}
	}
}

func (w *workflowRuntime) claimDurableState(c supervise.Claim, state supervise.ClaimState) {
	if state == supervise.StateWorking || state == supervise.StateFailed {
		w.releaseStopped.settled(c.Token)
	}
	w.podResume(c, state)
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

func (w *workflowRuntime) taskConfirmed(c supervise.Claim) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		fact := intake.TaskConfirmed{Issue: c.Issue, Role: c.Role, Generation: c.Generation}
		id, delivery := fmt.Sprintf("task-confirmed:%s:%d", c.Token, c.Generation), ""
		if p := c.Pending; p != nil {
			id, delivery = fmt.Sprintf("task-confirmed:%s:%s", c.Token, p.ID), p.ID
		}
		_, err := intake.ApplyFact(ctx, w.pool, "supervise", id, fact, w.handlers...)
		if err != nil {
			w.log.Warn("apply the confirmation of a task", "claim", c.Token, "error", err)
		}
		if w.taskConfirmedApplied != nil {
			w.taskConfirmedApplied(c.Token, delivery, err)
		}
	}()
}

// ownerToldStore is the supervision's store with one write more: the write of a claim with a
// confirmed delivery that carries an acceptance's owner step (supervise.Delivery.OwnerStep, the
// boot's start for an architect on an older plugin) records, in that same transaction, whom that
// step reached, by the one rule of told (ownerToldMark, with the claim's own session as the
// recipient: the turn that took the task ran in it), as an owner-step notice's publish records it
// (outbox's ownerStepTold). So no restart and no ready of the same session can come between the
// confirmation and the mark: the owner's catch-up at a later ready of that session tells the step
// no second time (workflow's toldThisSession). The mark binds to that exact run while it is open
// (record.Store.MarkOwnerStepTold); a run that ended marks nothing. Every other write is the
// store's own.
type ownerToldStore struct {
	supervise.Store
	st      *store.Store
	records record.Store
}

// recordingOwnerTold is st as the supervision writes it, with the owner-step receipt of a
// confirmation written in the confirmation's own transaction (ownerToldStore).
func recordingOwnerTold(st *store.Store, records record.Store) supervise.Store {
	return ownerToldStore{Store: st, st: st, records: records}
}

func (s ownerToldStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) error {
	if d.OwnerStep == nil || d.ConfirmedAt.IsZero() {
		return s.Store.PutClaimAndDelivery(ctx, c, d)
	}
	return store.Transact(ctx, s.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.st.PutClaimAndDeliveryTx(ctx, tx, c, d); err != nil {
			return err
		}
		return markOwnerToldTx(ctx, tx, s.records, c, d)
	})
}

// markOwnerToldTx records, in tx, whom the owner step a confirmed delivery d of claim c carries
// reached (supervise.Delivery.OwnerStep), by the one rule of told (ownerToldMark, with the claim's
// own session as the recipient), on that exact run while it is open
// (record.Store.MarkOwnerStepTold). A delivery that carries no owner step, or that no turn has
// confirmed, records nothing, and so does a run that ended. Every write of a claim with such a
// confirmed delivery calls it in that write's transaction: the supervision's (ownerToldStore) and
// a pause's stop (projectPause.stopTx).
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
	if c.Issue == "" || w.admission == nil {
		return
	}
	notice := record.Notice{Kind: record.ProviderErrorsNotice, Role: c.Role, Reason: reason}
	tellsArchitect := !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree)
	told := record.ControllerNotice(notice)
	told.Claim = intake.NamedClaim(c)
	go func() {
		ctx, cancel := context.WithTimeout(pg.Worker(context.Background(), pg.ClassSupervise), readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			if tellsArchitect {
				row, err := record.NewOutboxRow(c.Issue, notice, time.Now().UTC())
				if err != nil {
					return err
				}
				if err := w.records.Enqueue(ctx, tx, row); err != nil {
					return err
				}
			}
			return w.admission.TellController(ctx, tx, told, c.Issue)
		}); err != nil {
			w.log.Warn("queue the provider-errors notices of a run of provider errors", "claim", c.Token, "tellsArchitect", tellsArchitect, "error", err)
		}
	}()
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
