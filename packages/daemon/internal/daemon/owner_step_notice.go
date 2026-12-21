package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerStepStaleLine is the line of an owner-step that finished undelivered (deliverNotice).
const ownerStepStaleLine = "outbox owner-step finished undelivered: its run is no longer open"

// ownerStepRuns says whether the notice's stored run of the current generation remains open
// and the issue stands unheld. An ended run or a held issue makes the notice stale.
func (r *outbox) ownerStepRuns(ctx context.Context, issue string, step record.NoticeStep) (bool, error) {
	var runs bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Hold != nil {
			return err
		}
		run, ran, err := r.records.RunOfNotice(ctx, tx, issue, step)
		runs = err == nil && ran && run.Mark == record.RunOpen
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the run of %s's owner-step still runs: %w", issue, err)
	}
	return runs, nil
}

// prepareOwnerStep verifies the live architect's App before the outbox tells it to work. An
// earlier launch's check or a withdrawn run cannot authorize delivery.
func (r *outbox) prepareOwnerStep(ctx context.Context, issue string, step record.NoticeStep, owner supervise.Claim) (bool, error) {
	if step.Generation == 0 || r.supervisor == nil {
		return true, nil
	}
	slot, ok := r.supervisor.deps.Runtime.(runtime.SlotCredentials)
	if !ok {
		return true, nil
	}
	var role claim.Role
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issueRow, err := r.records.Issue(ctx, tx, issue)
		if err != nil || issueRow == nil || issueRow.Hold != nil {
			return err
		}
		run, found, err := r.records.RunOfNotice(ctx, tx, issue, step)
		if err != nil || !found || run.Mark != record.RunOpen || run.Claim != owner.Token {
			return err
		}
		role = claim.Role(run.Kept.Role)
		if role == "" || role == "acceptance" {
			role = claim.RoleArchitect
		}
		return nil
	})
	if err != nil || role == "" {
		return false, err
	}
	if owner.Locator == nil {
		return false, fmt.Errorf("%w: %s has not started the owner slot", errNoticeWaits, owner.Token)
	}
	if err = slot.WriteSlotCredential(ctx, *owner.Locator, role, func(ctx context.Context) (bool, error) {
		return r.ownerStepRuns(ctx, issue, step)
	}); err == nil {
		err = slot.SlotHoldsCredential(ctx, *owner.Locator, role)
	}
	switch {
	case errors.Is(err, runtime.ErrAwaitsPodUpdate) && role == claim.RoleArchitect:
		// A launcher that cannot check a live credential could not have acquired an elevated App.
	case errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate):
		return false, fmt.Errorf("%w: %s's %s credential is not ready: %w", errNoticeWaits, owner.Token, role, err)
	case err != nil:
		return false, err
	}
	current := r.supervisedClaim(owner.Token).Claim
	if current.Locator == nil || current.Locator.Incarnation != owner.Locator.Incarnation || current.Session != owner.Session {
		return false, fmt.Errorf("%w: %s's owner slot changed before delivery", errNoticeWaits, owner.Token)
	}
	return r.ownerStepRuns(ctx, issue, step)
}

// ownerStepTold records on the run step names whom its owner-step reached
// (record.Store.MarkOwnerStepTold), in a transaction of its own before the row is finished, by the
// one rule of told (ownerToldMark). A published row is deleted, so this is what the owner's
// catch-up at a later ready reads to tell the acceptance only to a session that was not given it
// (workflow's claimReady): between the publish and the row's deletion the row itself is still
// queued, which that ready reads as the acceptance being told already. A mark that names nobody
// records nothing. It writes no end of the notice: the row's finish writes that (finishOwnerStep).
func (r *outbox) ownerStepTold(ctx context.Context, issue string, step record.NoticeStep, told supervise.Claim, recipient string) error {
	mark, ok := ownerToldMark(told, recipient)
	if !ok {
		return nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		run, ok, err := r.records.RunOfNotice(ctx, tx, issue, step)
		if err != nil || !ok {
			return err
		}
		return r.records.MarkOwnerStepTold(ctx, tx, run.Ref, mark)
	}); err != nil {
		return fmt.Errorf("record whom the owner-step of %s reached: %w", issue, err)
	}
	return nil
}

// ownerStepKey is the key an owner-step notice's payload carries its run under
// (record.Notice.OwnerStep), as the payload's JSON spells it: a key and its colon, which no string
// value holds unescaped.
var ownerStepKey = []byte(`"ownerStep":`)

// ownerStepOfRow is the run that row tells where row is an owner-step (record.Notice.OwnerStep),
// and nil for every other row: what the finish of a row reads to end the notice (finishOwnerStep).
// Only a notice row whose payload holds the owner-step's key is decoded, so the finish of every
// other row decodes nothing the executor decoded already. A payload that does not decode is no
// owner-step here: the executor refused it before.
func ownerStepOfRow(row record.OutboxRow) *record.NoticeStep {
	if row.Kind != record.OutboxKindNotice || !bytes.Contains(row.Payload, ownerStepKey) {
		return nil
	}
	var notice struct {
		OwnerStep *record.NoticeStep `json:"ownerStep"`
	}
	if err := json.Unmarshal(row.Payload, &notice); err != nil {
		return nil
	}
	return notice.OwnerStep
}

// finishOwnerStep finishes row, an owner-step of the run step names, in tx, and records the
// outbox's now as the end of its notice beside the delete (record.Store.MarkOwnerStepEnded): the
// moment the row left the queue, told or not. The owner's silence runs from that end
// (workflow.OwnerSilentSince), so the periodic pass tells the owner once more after the bound,
// once whatever refused or ended the notice has cleared. A notice published at T0 whose row is
// finished at T1 ends at T1, since the end is written in the finish's own transaction, never
// before it.
//
// The end is written only where the delete removed the row under the caller's lease
// (record.Store.FinishLeasedOutbox): a worker whose lease expired, and whose row another worker
// leased, published and finished since, deletes nothing and writes no end, so the end stays the
// other worker's. That lost lease is returned to the caller (record.ErrOutboxLeaseLost): finish
// ignores it, and endRefused aborts its transaction so no refusal line is logged for a row this
// worker did not remove. The write is bound to the notice's run, so the late end of a notice of an
// earlier run writes nothing.
//
// Every end of an owner-step row reaches here, the telling and each end without one: an executor
// that returns nil has its row finished by settle's finish; a notice the listener refuses for the
// message itself (messageRefused, permanentRefusal) reaches finishRefused, which finishes it here
// too, through endRefused, so its notice ends beside the delete either way. A copy a receipt_timeout
// answer queued (reholdNotice) is a row of its own and ends its notice again when it finishes;
// while it is queued, the periodic pass tells the owner nothing (workflow's owedOwnersStep).
func (r *outbox) finishOwnerStep(ctx context.Context, tx pgx.Tx, row record.OutboxRow, step record.NoticeStep) error {
	if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		return err
	}
	run, ok, err := r.records.RunOfNotice(ctx, tx, row.Issue, step)
	if err != nil || !ok {
		return err
	}
	return r.records.MarkOwnerStepEnded(ctx, tx, run.Ref, r.now())
}

// ownerToldMark is the one rule of whom an owner-step reached (record.OwnerTold): recipient, the
// session the listener says it forwarded the publish to (notify.HTTPPublisher.Publish), where
// it names one. told, the owner's claim as it was read before the publish, adds its launch only
// where that claim runs in recipient's session: a relaunch into a fresh session during the
// publish can hand the role to the fresh session before the listener forwards, and the claim read
// before names the session it left, whose launch is not the fresh session's. So the fresh session
// is recorded, by its session alone, and its ready tells it nothing more. A listener that names
// no recipient leaves told alone, launch and session, so the same relaunch then tells the fresh
// session the acceptance once more: a repeat, never an acceptance left untold. The catch-up
// decides a mark that names a session by that session alone, and only a mark with no session, a
// claim that recorded none, by its launch (workflow's toldThisSession). ok is false for a mark that
// names nobody, which records nothing, so the owner's next ready tells the acceptance again.
func ownerToldMark(told supervise.Claim, recipient string) (record.OwnerTold, bool) {
	mark := record.OwnerTold{Launch: told.Generation, Session: told.Session}
	if recipient != "" && !told.HoldsSession(recipient) {
		mark = record.OwnerTold{Session: recipient}
	}
	return mark, mark != record.OwnerTold{}
}
