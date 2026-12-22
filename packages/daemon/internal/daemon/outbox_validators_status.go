package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// statusValidation is what a status row's validator (validateStatus) holds and read for its
// executor (status): the release of the issue's lock it took, which the executor defers, the rule
// of the row's kind (ruleFor), and the issue as Dispatch showed it under that lock, which the
// row's checks judged and its first write is fenced on. For a set-back that is the read made after
// the fence it may post first (fenceUnlanded).
type statusValidation struct {
	unlock func()
	rule   statusRowRule
	issue  dispatch.Issue
}

// validateStatus holds a status row, under its issue's lock, to what decides whether its write is
// still owed, and drops one that is not: a row whose lease no longer holds once it has the lock,
// then what its kind holds it to against the issue Dispatch shows (statusRowRule.stale), which for a
// set-back is the read after the fence it may post first (fenceUnlanded). A row it keeps goes to its
// executor holding the lock, whose release the executor defers; a row it drops, or whose check
// fails, releases the lock here. The test seam and the checks of the outbox itself (a Dispatch
// client, a rule for the row's kind) come first, before the lock, as they did when the executor
// asked them.
func (r *outbox) validateStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (statusValidation, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return statusValidation{}, outboxkit.Verdict{}, errors.New("dispatch status executor has no Dispatch client")
	}
	if r.beforeStatusWrite != nil {
		r.beforeStatusWrite(row)
	}
	rule, err := ruleFor(payload.Kind)
	if err != nil {
		return statusValidation{}, outboxkit.Verdict{}, fmt.Errorf("outbox row %d: %w", row.ID, err)
	}
	// The row reads and writes under its issue's lock, which an acceptance holds from its read of
	// Dispatch until its fact commits: no row writes between the acceptance's write and its fact,
	// and a row queued before it reads the record as that fact left it (overAcceptance).
	unlock := r.issueLocks.Lock(row.Issue)
	kept := false
	defer func() {
		if !kept {
			unlock()
		}
	}()
	issue, why, err := r.statusStands(ctx, row, payload, rule)
	if err != nil || why != "" {
		return statusValidation{}, outboxkit.Verdict{Drop: why}, err
	}
	kept = true
	return statusValidation{unlock: unlock, rule: rule, issue: issue}, outboxkit.Verdict{}, nil
}

// statusStands asks, holding the issue's lock, whether row's write is still owed: why it is not, or
// nothing with the issue read its write is fenced on. A set-back first settles the request it undoes
// (fenceUnlanded), which may post a fence and read the issue again, so its checks judge, and its
// write is fenced on, the read made after the fence; every other kind's read stands as it was made.
func (r *outbox) statusStands(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule) (dispatch.Issue, string, error) {
	// A row the lane claimed before it waited on the lock may have been deleted meanwhile: the
	// set-back an acceptance queued before its request, which the act's fact drops once taken
	// (workflow's closeRoot, signOff), or which the route deletes once nothing is left to undo (the
	// API's retireSetBack). Its in-memory payload would still run, so the row reads its
	// own lease, without moving it, and where the lease no longer holds it finishes with no Dispatch
	// read or write: its finish fences on the lease token and deletes nothing.
	var held bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return dispatch.Issue{}, "", fmt.Errorf("read the lease of outbox row %d after its issue's lock: %w", row.ID, err)
	}
	if !held {
		r.log.Info("outbox status write finished without reading or writing Dispatch: its row was dropped, or another lane leased it, while it waited on its issue's lock",
			"row", row.ID, "issue", row.Issue)
		return dispatch.Issue{}, "its row was dropped, or another lane leased it, while it waited on its issue's lock", nil
	}
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return dispatch.Issue{}, "", fmt.Errorf("read Dispatch issue %s before status write: %w", row.Issue, err)
	}
	if issue, err = r.fenceUnlanded(ctx, row, payload, issue); err != nil {
		return dispatch.Issue{}, "", err
	}
	why, err := rule.stale(ctx, r, row, payload, issue)
	return issue, why, err
}

// statusSuperseded is what a status row of every kind but a set-back and a hand-over is held to
// after its kind's own check. Somebody moved the issue after the row read it (statusMoved), so the
// write this row carries is superseded and the row finishes having written nothing; or the write
// would take Dispatch off an acceptance or a close the daemon records (overAcceptance). A kind with
// something of its own to settle when the issue moved — a hand-over's fence — settles it in its own
// check, which is why these are asked after it rather than before.
func (r *outbox) statusSuperseded(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (string, error) {
	if statusMoved(payload, issue) {
		return "somebody moved its issue to another status since it was queued", nil
	}
	if over, err := r.overAcceptance(ctx, row, payload, issue); err != nil || !over {
		return "", err
	}
	return "the daemon records the acceptance or the close Dispatch shows", nil
}

// stale holds an ordinary row to the checks every kind shares (statusSuperseded). A next change's
// todo, a move inside the workflow too, takes the same (nextChangeRule).
func (ordinaryRule) stale(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (string, error) {
	return r.statusSuperseded(ctx, row, payload, issue)
}

// stale holds a person's handover to the label that person put on the issue, then to the checks
// every kind shares. A row whose issue has moved since is superseded, which those checks settle,
// so the label is asked about only while the move this row answers still stands: a person who
// parked the root since is let stand silently rather than reported as one who took the label off.
func (personHandoverRule) stale(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (string, error) {
	if !statusMoved(payload, issue) && !r.personHandoverStands(row, issue) {
		return "the issue no longer carries the label of the person's handover", nil
	}
	return r.statusSuperseded(ctx, row, payload, issue)
}

// stale holds a set-back to its checks on the read made after the fence it may post first
// (fenceUnlanded, which statusStands asks before this), in this order. The question of this kind's
// own comes first: whether the status changed after the write this row undoes (setBackOwed). It is
// asked before the stop at a third status that every kind shares (statusMoved), because Dispatch
// can show the observed status again after a later move: the owning architect's icebox and then
// backlog end where a worker's backlog stood, and only the events between them say that the move
// came. When the read ends at that write (issue.LastSeq <= payload.ObservedSeq), no event follows
// the write, so the write is owed and the events are not read. A change that lands after the read
// is refused ISSUE_CHANGED by the write, which is fenced on the read's sequence (writeStatus), and
// stillWanted asks setBackOwed then. A set-back with no write left finishes with the seeds the
// events it read may owe (setBackStands); one that finds the issue moved to a third status finishes
// with the seeds the move may owe (finishUnwrittenReading); and one over an acceptance or a close
// the daemon records finishes having written nothing (overAcceptance).
func (reassertRule) stale(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (string, error) {
	if issue.LastSeq > payload.ObservedSeq {
		owed, err := r.setBackStands(ctx, row, payload)
		if err != nil {
			return "", err
		}
		if !owed {
			return "its issue's status changed after the write it undoes", nil
		}
	}
	if statusMoved(payload, issue) {
		if err := r.finishUnwrittenReading(ctx, row, payload); err != nil {
			return "", err
		}
		return "somebody moved its issue to another status since it was queued", nil
	}
	if over, err := r.overAcceptance(ctx, row, payload, issue); err != nil || !over {
		return "", err
	}
	return "the daemon records the acceptance or the close Dispatch shows", nil
}

// stale holds a hand-over to the child as Dispatch shows it and to its fence. A person's move
// superseded the hand-over, so the fence it left goes with it (dropHandover). A fence that no
// longer holds finishes the row, a cancelled one dropped (handOverHolds); it is asked after the
// move, since asked first it would leave the fence of a row whose child moved. The checks every
// kind shares are not asked: the move is asked here, and an acceptance is no hand-over's question.
func (handOverRule) stale(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (string, error) {
	if statusMoved(payload, issue) {
		if err := r.dropHandover(ctx, row.Issue, payload); err != nil {
			return "", err
		}
		return "a person moved the child, so its hand-over's fence is dropped", nil
	}
	holds, err := r.handOverHolds(ctx, row, payload)
	if err != nil || holds {
		return "", err
	}
	return "the hand-over no longer holds", nil
}

// stale asks the one question a close has of its own (closeStands): whether the close this row
// carries is still the record's; then the checks every kind shares. A row's first attempt is not
// its first chance to be stale — an attempt that ended in a backoff, a Dispatch that answered 5xx,
// or a daemon that restarted before the write leaves the row to a fresh attempt hours later — and
// a person's reopen in that time would otherwise be closed again by the write this row has been
// holding.
func (closeRule) stale(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (string, error) {
	stands, err := closeStands(ctx, r, row, payload)
	if err != nil {
		return "", err
	}
	if !stands {
		return "the issue was taken back into the workflow in a generation of its own", nil
	}
	return r.statusSuperseded(ctx, row, payload, issue)
}
