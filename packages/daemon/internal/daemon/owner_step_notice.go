package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerStepStaleLine is the line of an owner-step that finished undelivered (deliverNotice).
const ownerStepStaleLine = "outbox owner-step finished undelivered: its acceptance no longer runs"

// ownerStepRuns says whether the run of issue's acceptance an owner-step names still runs: the
// step's task works the issue at accepting (record.Issue.TaskWorksAt: its acceptance, the
// architect's step, runs unheld), and the place's latest run is open at the count of starts the
// notice names. A run that ended, one a later start replaced, and a hold of the step make the notice
// stale, a hold of the task alone among them: the acceptance of a task held beside another task's
// working step is no running acceptance, though the issue stands unheld in that step's phase. A
// notice that names no task, which no writer queues (workflow's tellOwner names its step's), is
// judged on the issue as before: it runs while the issue stands unheld.
func (r *outbox) ownerStepRuns(ctx context.Context, issue string, step record.NoticeStep) (bool, error) {
	var runs bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil {
			return err
		}
		if step.Task != "" && !stored.TaskWorksAt(step.Task, phase.Accepting) || step.Task == "" && stored.Hold != nil {
			return nil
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
// records nothing. It writes no end of the notice: the row's finish writes that (finishOwnerStep).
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
// other worker's. The write is bound to the notice's run, so the late end of a notice of an earlier
// run writes nothing.
//
// Every end of an owner-step row reaches here, the telling and each end without one, since each
// returns nil to the executor's caller, which finishes the row (settle's finish): a notice is never
// a failure no retry repairs (permanentRefusal), so no owner-step row reaches finishRefused. A copy
// a receipt_timeout answer queued (reholdNotice) is a row of its own and ends its notice again
// when it finishes; while it is queued, the periodic pass tells the owner nothing (workflow's
// owedOwnersStep).
func (r *outbox) finishOwnerStep(ctx context.Context, tx pgx.Tx, row record.OutboxRow, step record.NoticeStep) error {
	if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		if errors.Is(err, record.ErrOutboxLeaseLost) {
			return nil
		}
		return err
	}
	return r.records.MarkOwnerStepEnded(ctx, tx, row.Issue, step, r.now())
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
