package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// sendDeferred is an absolute local evaluation target, not another observation of the original
// relative HTTP 429. It deliberately unwraps no publish error, so evaluating a held send cannot
// add the same server wait again. Validity and expiry checks run before this gate on every try.
// beforeRoleSend marks it routine (wait.Routine): the floor ends on its own, so a deferred row's
// attempts after its first stay at Debug however long the floor lasts.
type sendDeferred struct{ at time.Time }

func (d sendDeferred) Error() string {
	return "role publication waits until " + d.at.UTC().Format(time.RFC3339Nano)
}
func (sendDeferred) Is(err error) bool { return err == wait.ErrWaiting }

func (d sendDeferred) scheduleRetry(_ time.Time, retry *record.OutboxRetry) {
	retry.NextAt = d.at
	retry.EvaluateAt = &d.at
}

// boundedRoleRetry carries the applicable end already read by keptRoleMessageEnded. It is not
// persisted state: the next evaluation re-reads LastReady and wake-coming before deciding an end.
type boundedRoleRetry struct {
	err error
	at  time.Time
}

func (e boundedRoleRetry) Error() string { return e.err.Error() }
func (e boundedRoleRetry) Unwrap() error { return e.err }

func (e boundedRoleRetry) scheduleRetry(now time.Time, retry *record.OutboxRetry) {
	scheduleOutboxRetry(e.err, now, retry)
	if e.at.After(now) && (retry.EvaluateAt == nil || e.at.Before(*retry.EvaluateAt)) {
		retry.EvaluateAt = &e.at
	}
}

// listenerRetry adapts the publisher's wait at the publication boundary. The notification
// package knows the HTTP answer, but no daemon scheduling types.
type listenerRetry struct{ err error }

func (e listenerRetry) Error() string { return e.err.Error() }
func (e listenerRetry) Unwrap() error { return e.err }

func (e listenerRetry) scheduleRetry(now time.Time, retry *record.OutboxRetry) {
	if after := notify.RetryAfter(e.err, now); after > 0 {
		retry.RetryAfterAt = new(now.Add(after))
	}
}

func withListenerRetry(err error) error {
	if err == nil {
		return nil
	}
	var after notify.ErrRetryAfter
	if errors.As(err, &after) {
		return listenerRetry{err: err}
	}
	return err
}

func (r *outbox) beforeRoleSend(ctx context.Context, row record.OutboxRow) error {
	var state record.OutboxSendState
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		state, err = r.records.OutboxSendState(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return err
	}
	if !state.Leased {
		return record.ErrOutboxLeaseLost
	}
	if state.Ended {
		return record.ErrNoticeEnded
	}
	if state.RetryAfterAt != nil && state.RetryAfterAt.After(r.clockNow()) {
		return wait.Routine(sendDeferred{at: *state.RetryAfterAt})
	}
	return nil
}

// noticeEndedLocally is a Notice row whose own execution already ran its pre-end action (a
// hand-over, a parked decision or a controller copy, each written under the row's lease by
// leasedSettle, the line of a notice no architect will take, or the one line of a close-wait
// notice whose issue left verifying) and now commits its logical terminal end in one transaction
// with its leased finish (endNotice), as the end of a notice a final answer refused does
// (finishRefused): a lost finish loses that end with it, and the row's next run evaluates it
// again. outcome is why a notice nobody will hear ended undelivered, "" for an end that names
// none. A notice of a pod no path can read writes it on the store's record of that read in that
// same transaction (noReaderEnd): a re-hold of an earlier publish clears that record while the
// logical notice is open, so a record written before the end could be cleared after it, and no row
// of the notice would write it again. Bare record.ErrNoticeEnded instead marks a row that observed
// state.Ended: another row of a notice that ended, which the end left in place (record's
// endLogicalNotice) so that its own finish runs its own duties, a kept-claim hand-over among them,
// or the same row run again after its re-hold committed the end and its finish was lost, whose end
// stands.
type noticeEndedLocally struct {
	outcome string
}

func (noticeEndedLocally) Error() string { return record.ErrNoticeEnded.Error() }
func (noticeEndedLocally) Unwrap() error { return record.ErrNoticeEnded }

// settleLocks says which locks a settlement written on a Notice row's behalf takes before the row
// under its lease (lockSettlement).
type settleLocks struct {
	// kept: it may change the kept rows the row's tree is owed or the row claims (settleTold).
	kept bool
	// handOver: it may hand the row's claims over to a fresh catch-up (workflow.Engine.HandOverKept),
	// which queues and drops catch-ups under every fact.
	handOver bool
}

// takesKept is whether a settlement under these locks takes kept rows (lockSettlement), which it
// does only under every fact.
func (l settleLocks) takesKept() bool { return l.kept || l.handOver }

// lockSettlement takes, in the repository's order, what a settlement of row takes before the row's
// decisions, logical key and row (record.LockLeasedNotice). A settlement that takes kept rows
// holds every fact first, as every composer of a tree does (UnclaimedKept's callers) and every
// move of an issue between trees: the project barrier held exclusive, which its transaction's
// runner takes before any other lock (leasedSettle, endNotice, reholdNotice), and which
// treelock.Ensure refuses to take in a transaction the runner did not open. Then, in one ascending
// pass per table (record.LockKept), it takes the kept rows of the row's tree and of every tree a
// hand-over composes for (record.KeptClaimTrees), every one the row claims, and for a hand-over
// every one the catch-ups of those trees' roots claim, which the hand-over's drop of those
// catch-ups releases; then for a hand-over the catch-up lock of the row's issue, which a claim of
// the row and that drop take (record.LockCatchUps). After the row's key, the settlement waits on no
// kept row it does not hold already.
func (r *outbox) lockSettlement(ctx context.Context, tx pgx.Tx, issue string, claims int64, lock settleLocks) error {
	if !lock.takesKept() {
		return nil
	}
	if err := treelock.Ensure(ctx, tx); err != nil {
		return fmt.Errorf("serialize the settlement with every fact: %w", err)
	}
	tree, err := r.treeOfIssue(ctx, tx, issue)
	if err != nil {
		return err
	}
	trees := []string{tree}
	if lock.handOver {
		claimed, err := record.KeptClaimTrees(ctx, tx, claims)
		if err != nil {
			return err
		}
		trees = append(trees, claimed...)
	}
	if err := record.LockKept(ctx, tx, record.KeptSet{Trees: trees, ClaimedBy: claims, CatchUps: lock.handOver}); err != nil {
		return err
	}
	if lock.handOver {
		if err := record.LockCatchUps(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

// leasedSettle writes, in one transaction, a settlement a run of Notice row writes on the row's
// behalf before the row's end: it takes lock's locks (lockSettlement), then holds the row under
// the lease that ran it (record.LockLeasedNotice), then writes. A row gone, or one another run's
// lease holds by then, answers record.ErrOutboxLeaseLost and writes nothing, so a run whose lease
// lapsed changes no decision, claim, mark or row of the run that holds the row now. A settlement
// that takes kept rows runs under the runner, with the project barrier held exclusive before every
// other lock (store.TransactScoped); any other runs in a plain transaction, or joins the one its
// caller holds open (noReaderNoticeDelivered).
func (r *outbox) leasedSettle(ctx context.Context, row record.OutboxRow, lock settleLocks, write func(context.Context, pgx.Tx) error) error {
	settle := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.lockSettlement(ctx, tx, row.Issue, row.ID, lock); err != nil {
			return err
		}
		if _, err := record.LockLeasedNotice(ctx, tx, row); err != nil {
			return err
		}
		return write(ctx, tx)
	}
	if lock.takesKept() {
		return store.TransactScoped(ctx, r.pool, "settle what a notice named", treelock.Exclusive(), settle)
	}
	return store.Transact(ctx, r.pool, settle)
}

// finishEndedNotice finishes row on ended, the end of its logical notice that its run returned or
// its retry found committed (settle). A local end (noticeEndedLocally) owes no hand-over, and its
// write on the record of a read of a pod no path can read goes first in the finish's transaction
// (endNotice's follow); a bare record.ErrNoticeEnded hands over what a row the end left in place
// still claims before finalizing its own lease. The settlement of what its catch-up named
// (settleTold, and for such a row supersededKeptIn), its terminal marker and its
// physical finish commit in one transaction, in the settlement's lock order (lockSettlement), then
// the decisions the row claims, its logical key and the row itself under its lease (EndNotice). A
// lease another run holds by then, or a row gone, rolls the whole transaction back, so a stale
// lease changes no decision, claim, marker, record or row; a successful send never enters this
// path and remains eligible for the existing receipt-timeout/exception rehold.
func (r *outbox) finishEndedNotice(ctx context.Context, row record.OutboxRow, ended error) error {
	var local noticeEndedLocally
	handOverKept := !errors.As(ended, &local)
	var noReader func(context.Context, pgx.Tx) error
	if local.outcome != "" {
		var err error
		if noReader, err = r.noReaderEnd(row, local.outcome); err != nil {
			return err
		}
	}
	err := r.endNotice(ctx, row, handOverKept, noReader, nil)
	if errors.Is(err, record.ErrOutboxLeaseLost) {
		return nil
	}
	return err
}

// endNotice is the one transaction of a notice row's local end (finishEndedNotice, for each local
// end a run returns, the drop of a close-wait notice whose issue left verifying among them, and the
// end of a notice a final answer refused, finishRefused), so a finish that is lost loses the end
// with it: follow where set, a write that takes the project barrier (noReaderEnd, for a refusal
// or a local end; store.EndNoReaderNoticeTx), then the settlement's locks, the
// terminal marker under the row's lease (EndNotice), the role notice the listener took for the row
// whose record did not commit (recordOwedNotice), the settlement of what its catch-up named and
// the physical finish; told runs once it commits. Where follow is set or the settlement takes kept
// rows, the transaction is the runner's, with the project barrier held exclusive before every
// other lock (store.TransactScoped); otherwise it is a plain one. A lease another run holds, or a
// row gone, answers record.ErrOutboxLeaseLost and rolls the whole transaction back.
func (r *outbox) endNotice(ctx context.Context, row record.OutboxRow, handOverKept bool, follow func(context.Context, pgx.Tx) error, told func()) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return err
	}
	notice, ok := payload.(record.Notice)
	if !ok {
		return fmt.Errorf("logical Notice end on outbox kind %s", row.Kind)
	}
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return err
		}
	}
	kept := notice.CatchUp != nil && notice.CatchUp.Kept != nil
	lock := settleLocks{kept: kept, handOver: kept && handOverKept}
	_, key := notice.Published(row.ID)
	end := func(ctx context.Context, tx pgx.Tx) error {
		if follow != nil {
			if err := follow(ctx, tx); err != nil {
				return err
			}
		}
		if err := r.lockSettlement(ctx, tx, row.Issue, row.ID, lock); err != nil {
			return err
		}
		if err := r.records.EndNotice(ctx, tx, row, r.clockNow()); err != nil {
			return err
		}
		// After EndNotice, which locks the row's decisions and logical key before the row itself:
		// the notice's write updates the row.
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if handOverKept {
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notice finished without publishing: its logical notice already ended",
					"row", row.ID, "kind", notice.Kind, "issue", row.Issue)
			})
		}
		if told != nil {
			pg.OnCommit(ctx, told)
		}
		if lock.kept {
			if err := r.settleToldIn(ctx, tx, row, notice); err != nil {
				return fmt.Errorf("tell the decisions the catch-up of %s named: %w", row.Issue, err)
			}
		}
		if lock.handOver {
			if err := r.supersededKeptIn(ctx, tx, row.ID, key); err != nil {
				return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row.ID, row.Issue, err)
			}
		}
		if step := ownerStepOfRow(row); step != nil {
			return r.finishOwnerStep(ctx, tx, row, *step)
		}
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	}
	if follow != nil || lock.takesKept() {
		return store.TransactScoped(ctx, r.pool, "end a notice", treelock.Exclusive(), end)
	}
	return store.Transact(ctx, r.pool, end)
}

// endReportedNoticeIn ends reported's logical notice inside tx (record.EndNoticeSend) and wakes
// its issue's notice lane once tx commits.
func (r *outbox) endReportedNoticeIn(ctx context.Context, tx pgx.Tx, reported reportedNotice) error {
	if err := record.EndNoticeSend(ctx, tx, reported.row, r.clockNow()); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { r.wake(reported.issue, record.OutboxKindNotice) })
	return nil
}

func (r *outbox) clockNow() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}
