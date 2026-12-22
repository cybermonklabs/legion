package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerStepStaleLine is the line of an owner-step that finished undelivered (deliverNotice).
const ownerStepStaleLine = "outbox owner-step finished undelivered: its acceptance no longer runs"

// This retry is still owed, but does not order unrelated notices behind work it cannot deliver.
const ownerStepPluginUnavailable = "owner acceptance plugin unavailable:"

func ownerStepUnavailable(lastError string) bool {
	return strings.HasPrefix(lastError, ownerStepPluginUnavailable)
}

// ownerStepRuns says whether the notice's stored run of the current generation remains open
// and the issue stands unheld. An ended run or a held issue makes the notice stale.
func (r *outbox) ownerStepRuns(ctx context.Context, issue string, generation uint64, step record.NoticeStep) (bool, error) {
	var runs bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Generation != generation || stored.Hold != nil || !record.InWorkflow(*stored) {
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

func (r *outbox) admitOwnerStep(ctx context.Context, row record.OutboxRow, issue record.Issue, architect claim.Token, notice record.Notice) (supervise.NoticeRegistration, error) {
	machine, ok := r.supervisor.Machine(architect)
	if !ok {
		return supervise.NoticeRegistration{}, fmt.Errorf("%w: notice row %d waits for %s to register", errNoticeWaits, row.ID, architect)
	}
	floor := ownerStepPluginFloor(notice)
	step := *notice.OwnerStep
	checked, ready, err := machine.AdmitNotice(ctx, floor, func(ctx context.Context) (bool, error) {
		return r.ownerStepRuns(ctx, issue.Key, issue.Generation, step)
	})
	if ready {
		return checked, nil
	}
	var unavailable *supervise.PluginContractUnavailable
	if errors.As(err, &unavailable) && !unavailable.InstallUnknown {
		if !ownerStepUnavailable(row.LastError) {
			r.log.Warn("outbox owner-step waits for an unavailable plugin",
				"row", row.ID, "issue", row.Issue, "claim", architect, "registered", unavailable.Registered, "required", unavailable.Required)
		}
		return supervise.NoticeRegistration{}, routineWaiting{
			err: fmt.Errorf("%s %w: %w", ownerStepPluginUnavailable, errNoticeWaits, err),
		}
	}
	if err != nil {
		return supervise.NoticeRegistration{}, fmt.Errorf("%w: notice row %d needs %s on plugin contract %d: %w", errNoticeWaits, row.ID, architect, floor, err)
	}
	return supervise.NoticeRegistration{}, fmt.Errorf("%w: notice row %d waits for %s on plugin contract %d", errNoticeWaits, row.ID, architect, floor)
}

func ownerStepPluginFloor(notice record.Notice) int {
	if notice.MinPluginContract > 0 {
		return notice.MinPluginContract
	}
	// An open notice can have been queued before this release started stamping it.
	return api.AcceptancePluginContract()
}

// Envoy checks its registration at the forwarding boundary, after Legion checks its own.
// A receiver that cannot report its launch did not take the notice.
func (r *outbox) refreshOwnerStepEnvoy(ctx context.Context, row record.OutboxRow, issue record.Issue, architect claim.Token,
	checked supervise.NoticeRegistration, notice record.Notice, refused error,
) error {
	if machine, ok := r.supervisor.Machine(architect); ok {
		step := *notice.OwnerStep
		if err := machine.RefreshNoticeEnvoy(ctx, checked, ownerStepPluginFloor(notice), func(ctx context.Context) (bool, error) {
			return r.ownerStepRuns(ctx, issue.Key, issue.Generation, step)
		}); err != nil {
			refused = errors.Join(refused, err)
		}
	}
	return r.waitForOwnerStepEnvoy(row, architect, "no Legion launch registered", refused)
}

func (r *outbox) waitForOwnerStepEnvoy(row record.OutboxRow, architect claim.Token, cause string, refused error) error {
	if !ownerStepUnavailable(row.LastError) {
		r.log.Warn("outbox owner-step waits for unavailable Envoy delivery",
			"row", row.ID, "issue", row.Issue, "claim", architect, "cause", cause)
	}
	return routineWaiting{err: fmt.Errorf("%s %w: %s: %w", ownerStepPluginUnavailable, errNoticeWaits, cause, refused)}
}

// ownerStepDelivery exists only after the listener stored a forward for the bound registration.
type ownerStepDelivery struct {
	owner claim.Token
	told  record.OwnerTold
}

func (r *outbox) settleOwnerStep(ctx context.Context, row record.OutboxRow, step record.NoticeStep, delivery ownerStepDelivery) error {
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return fmt.Errorf("finish outbox row %d: %w", row.ID, err)
		}
	}
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.finishOwnerStep(ctx, tx, row, step, delivery)
	})
	if errors.Is(err, record.ErrOutboxLeaseLost) {
		return nil
	}
	return err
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
func (r *outbox) finishOwnerStep(ctx context.Context, tx pgx.Tx, row record.OutboxRow, step record.NoticeStep, delivery ownerStepDelivery) error {
	if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		return err
	}
	run, ok, err := r.records.RunOfNotice(ctx, tx, row.Issue, step)
	if err != nil || !ok {
		return err
	}
	if delivery.owner != "" && run.Mark == record.RunOpen {
		current, err := r.records.LockOwnerRegistration(ctx, tx, delivery.owner)
		if err != nil {
			return err
		}
		// If ready saved the next launch first, it could still see this row pending.
		// Roll back the delete so the replacement can take the same notice. Otherwise,
		// ready cannot save that launch until the delete and its receipt are visible.
		if current != delivery.told {
			return routineWaiting{err: fmt.Errorf("%w: %w", errNoticeWaits, notify.ErrRegistrationChanged)}
		}
		if err := r.records.MarkOwnerStepTold(ctx, tx, run.Ref, delivery.told); err != nil {
			return err
		}
	}
	return r.records.MarkOwnerStepEnded(ctx, tx, run.Ref, r.now())
}

// ownerToldMark records the admitted launch and session on a bound publish's receipt. A notice
// with no admitted launch can only record its recipient, as earlier rows did.
func ownerToldMark(told supervise.NoticeRegistration, recipient string) (record.OwnerTold, bool) {
	mark := record.OwnerTold{Launch: told.Generation, Session: told.Session}
	if told.Session == "" {
		mark.Session = recipient
	} else if recipient != told.Session {
		return record.OwnerTold{}, false
	}
	return mark, mark != record.OwnerTold{}
}
