package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerStepStaleLine is the line of an owner-step that finished undelivered (deliverNotice).
const ownerStepStaleLine = "outbox owner-step finished undelivered: its acceptance no longer runs"

// ownerStepRuns says whether the run of issue's acceptance an owner-step names still runs: the
// issue stands unheld, and the place's latest run is open at the count of starts the notice names.
// A run that ended, one a later start replaced, and a hold of the issue make the notice stale.
func (r *outbox) ownerStepRuns(ctx context.Context, issue string, step record.NoticeStep) (bool, error) {
	var runs bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Hold != nil {
			return err
		}
		start, err := r.records.StepStarts(ctx, tx, issue, step.StepPlace())
		runs = err == nil && start.Run == record.RunOpen && start.Starts == step.Starts
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the run of %s's owner-step still runs: %w", issue, err)
	}
	return runs, nil
}

// ownerStepTold records on the run step names whom its owner-step reached
// (record.Store.MarkOwnerStepTold), in a transaction of its own before the row is finished, by the
// one rule of told (ownerToldMark). A published row is deleted, so this is what the owner's
// catch-up at a later ready reads to tell the acceptance only to a session that was not given it
// (workflow's claimReady): between the publish and the row's deletion the row itself is still
// queued, which that ready reads as the acceptance being told already. A mark that names nobody
// records nothing. The end of the notice, told or not, is notice's to write (ownerStepEnded).
func (r *outbox) ownerStepTold(ctx context.Context, issue string, step record.NoticeStep, told supervise.Claim, recipient string) error {
	mark, ok := ownerToldMark(told, recipient)
	if !ok {
		return nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MarkOwnerStepTold(ctx, tx, issue, step, mark)
	}); err != nil {
		return fmt.Errorf("record whom the owner-step of %s reached: %w", issue, err)
	}
	return nil
}

// ownerStepEnded records the outbox's now as the end of the owner-step of the run step names
// (record.Store.MarkOwnerStepEnded), in a transaction of its own before the row is finished. The
// owner's silence runs from that end (workflow.OwnerSilentSince), so the periodic pass tells the
// owner once more after the bound, once whatever refused or ended the notice has cleared. The
// write is bound to the notice's run, so the late end of a notice of an earlier run writes
// nothing. step is nil for every other notice, which records nothing.
//
// Two places call it, so no end of a row can leave it out: notice, for every row the notice
// executor finishes, told or not; and reholdNotice, for a copy a listener's report would queue
// again and does not, whose row the executor finished before (the last copy of a re-send, and a
// copy whose architect stopped with its finished tree).
func (r *outbox) ownerStepEnded(ctx context.Context, issue string, step *record.NoticeStep) error {
	if step == nil {
		return nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MarkOwnerStepEnded(ctx, tx, issue, *step, r.now())
	}); err != nil {
		return fmt.Errorf("record the end of the owner-step of %s: %w", issue, err)
	}
	return nil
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
// claim that recorded none, by its launch (workflow's toldNow). ok is false for a mark that names
// nobody, which records nothing, so the owner's next ready tells the acceptance again.
func ownerToldMark(told supervise.Claim, recipient string) (record.OwnerTold, bool) {
	mark := record.OwnerTold{Launch: told.Generation, Session: told.Session}
	if recipient != "" && !told.HoldsSession(recipient) {
		mark = record.OwnerTold{Session: recipient}
	}
	return mark, mark != record.OwnerTold{}
}
