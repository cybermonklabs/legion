package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// nextChangeRule judges the todo that starts an issue's next change (record.NextChangeStatusRow).
// What sets the kind apart is how its write is sent (nextChangeWrite), not whether the write is
// owed: it is a move inside the workflow, which an ordinary row made before the kind was its own,
// so each of its three decisions is the ordinary rule's.
type nextChangeRule struct{}

// firstAttempt settles nothing of its own, as the ordinary rule's.
func (nextChangeRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	return ordinaryRule{}.firstAttempt(ctx, r, row, payload, issue)
}

// stillWanted is the ordinary rule's (statusStillWanted): the change's todo is not written into an
// issue that left the workflow since the row read it. nextChangeWrite asks it too where an earlier
// run's request can no longer land (writeDead), since the issue changed after that request's read.
func (nextChangeRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	return ordinaryRule{}.stillWanted(ctx, r, row, payload, read)
}

// refused tells the architect what the issue holds, as the ordinary rule does (statusRefusalTold).
// The identity the row kept stays: the outbox never deletes one, so a request of the row that can
// still commit keeps its attribution.
func (nextChangeRule) refused(r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func(), bool) {
	return ordinaryRule{}.refused(r, row, payload, cause)
}

// writeOutcome is what the events after a request's sequence say of that request of a next
// change's todo (nextChangeWrite.recover).
type writeOutcome int

const (
	// writeOpen is no event after the request's sequence: the request may still land, and a
	// request at that sequence is the only other one that can, since the fence lets one through.
	writeOpen writeOutcome = iota
	// writeLanded is the request's write committed: the consumer met its event (MatchedSeq), or an
	// event after the request's sequence carries its UUID.
	writeLanded
	// writeDead is events after the request's sequence, none carrying its UUID: the sequence moved
	// past the request's fence, so it can never land.
	writeDead
)

// nextChangeWrite sends the todo that starts an issue's next change (record.NextChangeStatusRow)
// for one run of its row. The write goes marked with a UUID (dispatch.Client.SetStatusMarked),
// which Dispatch stores on the write's own event, so the consumer tells that event from every other
// todo by it, however far the record has moved on by the time the event comes back.
//
// writeStatus calls send for each request after its "already at its status" return, so no identity
// is kept for a write that is never sent, and it reads the issue again and judges the row by its
// rule where send says the issue changed under the request, as it does for every kind. The rules
// that make at most one of the row's requests land, and take no other writer's event for the row's:
//
//   - The UUID is made at the row's first request and kept for every later one, with the sequence
//     of the row's newest request and the round of its key (record.StatusWriteID). It is never in
//     the payload, and the outbox never deletes it.
//   - Each request's identity commits before the request goes (record.Store.PutStatusWriteAttempt),
//     under the row's lease: the consumer never meets an event whose identity is not kept, and a
//     row dropped or leased by another lane sends nothing.
//   - A request after one whose outcome is unknown goes only once the events after that request's
//     sequence settled it (recover): landed, the row is done; dead, it cannot land; open, the new
//     request goes at the same sequence under the same key, so one of the two at most passes the
//     fence. One UUID, sequence and round always go under one key, and a round moves only after a
//     refusal that wrote nothing.
//   - The answer is read for the router's 404 first (dispatch.NoRouteAtV2), whose answer names no
//     key and would read as unsettled, and then as the keyed layer's verdict (dispatch.VerdictOf),
//     before the outbox's permanent-refusal rule sees it: that rule takes every coded 409 but two
//     as permanent, KEY_IN_FLIGHT and KEY_COMMITTED among them, so an answer that settles nothing
//     goes back as text alone, carrying no *dispatch.Error, and the row retries on its backoff.
type nextChangeWrite struct {
	r    *outbox
	rule statusRowRule
	// id is the identity the row keeps, as the run's newest request left it: nil until the run's
	// first request reads it (first).
	id *record.StatusWriteID
	// patch is whether the rest of the run writes on PATCH (outbox.patchStatus), with no UUID, as
	// every other kind writes: Dispatch's router answered the marked write 404, so the Dispatch
	// that took it does not serve the route, and the row waits for no deploy. Its event then
	// carries no UUID and takes the path of every other todo. The row's next run, if there is one,
	// tries the marked write again after the events have settled the request before it.
	patch bool
}

// send makes the row's next request at read, the issue as the row read it last, and says whether
// the issue changed under it, for writeStatus to read the issue again and judge the row by its
// rule: Dispatch refused the request at that sequence, or the events after it settled the request
// as one that cannot land, and the row's write is not known to have landed.
func (w *nextChangeWrite) send(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	if w.id == nil {
		proceed, err := w.first(ctx, row, payload, &read)
		if err != nil || !proceed {
			return false, err
		}
	}
	if w.patch {
		return w.r.patchStatus(ctx, row, payload, read)
	}
	attempt := *w.id
	attempt.ReadSeq = read.LastSeq
	var kept bool
	if err := store.Transact(ctx, w.r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = w.r.records.PutStatusWriteAttempt(ctx, tx, attempt, row.LeaseToken)
		return err
	}); err != nil {
		return false, fmt.Errorf("keep the identity of %s's next change todo write %s at sequence %d before sending it: %w",
			row.Issue, attempt.WriteID, attempt.ReadSeq, err)
	}
	if !kept {
		w.r.log.Info("outbox next change's todo finished without writing: its row was dropped, or another lane leased it, before its marked write",
			"row", row.ID, "issue", row.Issue, "write_id", attempt.WriteID, "seq", attempt.ReadSeq)
		return false, nil
	}
	w.id = &attempt
	_, err := w.r.dispatch.SetStatusMarked(ctx, read, payload.Status, attempt.WriteID, attempt.KeyRound)
	return w.answer(ctx, row, payload, read, err)
}

// first reads the identity the row kept before this run. With none, the row has sent nothing, and
// its first request makes the UUID. With one, a request of an earlier run may still land or may
// have landed, so its outcome decides before anything is sent (recover): landed, the row is done
// and writes nothing more, whatever the issue shows now; open, the request goes again at that
// request's sequence and under its key; dead, the issue changed after that request's read, so the
// row writes, at read's sequence, only where its rule still wants the write.
func (w *nextChangeWrite) first(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read *dispatch.Issue) (bool, error) {
	var id *record.StatusWriteID
	if err := store.TransactWith(ctx, w.r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = w.r.records.StatusWriteOfRow(ctx, tx, row.ID)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the identity of %s's next change todo write, outbox row %d: %w", row.Issue, row.ID, err)
	}
	if id == nil {
		w.id = &record.StatusWriteID{WriteID: uuid.NewString(), Issue: row.Issue, OutboxRow: row.ID}
		return true, nil
	}
	w.id = id
	outcome, err := w.recover(ctx, row)
	if err != nil {
		return false, err
	}
	switch outcome {
	case writeLanded:
		w.landed(row)
		return false, nil
	case writeOpen:
		read.LastSeq = id.ReadSeq
		return true, nil
	default:
		return w.rule.stillWanted(ctx, w.r, row, payload, *read)
	}
}

// answer settles the marked request made at read, which err answered (the router's 404 first, then
// the keyed verdict, as nextChangeWrite says), and says whether the issue changed under it:
//
//   - the router's 404: the request wrote nothing, and the rest of the run writes on PATCH; the
//     events after read's sequence decide: landed (an earlier request of the row), done; open, a
//     PATCH at read's sequence; dead, the issue changed;
//   - landed: done;
//   - unsettled (no answer, a 5xx, a 2xx that names no key, KEY_IN_FLIGHT): an error that carries
//     no code, so the row retries on its backoff, and its next run reads the events first;
//   - KEY_COMMITTED: the events decide: landed, done; dead, the issue changed; open, an error that
//     carries no code;
//   - refused ISSUE_CHANGED: the events decide: landed, done; otherwise the issue changed;
//   - refused in a way dispatch.PermanentRefusal takes as permanent: Dispatch's refusal, which the
//     row is finished refused on (finishRefused, nextChangeRule.refused);
//   - refused in a way it does not (a credential's 403 such as LEGION_STATUS_SCOPE_REQUIRED, which
//     the keyed layer stores, or PARENT_CONTENDED): the request wrote nothing, so the row's key moves
//     to its next round (record.Store.BumpStatusWriteKey), and an error that carries no code. Its
//     retry goes under the new key, and is not answered with the refusal stored under the old one
//     for the key's whole life, as an unkeyed PATCH would take a fixed credential at once.
func (w *nextChangeWrite) answer(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue, err error) (bool, error) {
	if dispatch.NoRouteAtV2(err) {
		w.patch = true
		w.r.log.Info("outbox next change's todo met a Dispatch that does not serve the marked status write; the row writes on PATCH, with no UUID, for the rest of this run",
			"row", row.ID, "issue", row.Issue, "write_id", w.id.WriteID, "seq", read.LastSeq)
		outcome, err := w.recover(ctx, row)
		switch {
		case err != nil:
			return false, err
		case outcome == writeLanded:
			w.landed(row)
			return false, nil
		case outcome == writeOpen:
			return w.r.patchStatus(ctx, row, payload, read)
		default:
			return true, nil
		}
	}
	switch dispatch.VerdictOf(err) {
	case dispatch.Landed:
		return false, nil
	case dispatch.Unsettled:
		return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s at sequence %d: the answer settles nothing, so the row's next run reads the events after that sequence before it writes: %v",
			row.Issue, payload.Status, w.id.WriteID, read.LastSeq, err)
	case dispatch.Committed:
		outcome, recoverErr := w.recover(ctx, row)
		switch {
		case recoverErr != nil:
			return false, recoverErr
		case outcome == writeLanded:
			w.landed(row)
			return false, nil
		case outcome == writeDead:
			return true, nil
		default:
			return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s at sequence %d: Dispatch committed part of the request and no event after that sequence shows the write yet: %v",
				row.Issue, payload.Status, w.id.WriteID, read.LastSeq, err)
		}
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Code == "ISSUE_CHANGED" {
		outcome, recoverErr := w.recover(ctx, row)
		if recoverErr != nil {
			return false, recoverErr
		}
		if outcome == writeLanded {
			w.landed(row)
			return false, nil
		}
		return true, nil
	}
	if _, permanent := dispatch.PermanentRefusal(err); permanent {
		return false, fmt.Errorf("set Dispatch issue %s to %s: %w", row.Issue, payload.Status, err)
	}
	var bumped bool
	if bumpErr := store.Transact(ctx, w.r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		bumped, err = w.r.records.BumpStatusWriteKey(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); bumpErr != nil {
		return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s: Dispatch refused it without writing (%v), and the key's round did not move: %v",
			row.Issue, payload.Status, w.id.WriteID, err, bumpErr)
	}
	if !bumped {
		return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s: Dispatch refused it without writing (%v), and the row's lease no longer holds to move the key's round",
			row.Issue, payload.Status, w.id.WriteID, err)
	}
	return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s: Dispatch refused it without writing, so its retry goes under the key's round %d: %v",
		row.Issue, payload.Status, w.id.WriteID, w.id.KeyRound+1, err)
}

// recover reads what the events after the sequence of the row's newest request (w.id.ReadSeq) say
// of that request: every event, a comment's and a message's included, since any event moves the
// sequence the fence compares, so it cannot use intake.FirstStatusChange, which passes over them.
// Each event is read for its write's UUID (intake.StatusChangeOf), which only Dispatch's write of
// one of the row's requests stores, so no other writer's todo, at whatever sequence, is taken for
// the row's. A write the consumer already matched has landed with no read. A read that fails is
// the row's error, and the row retries on its backoff, as setBackOwed's read does.
func (w *nextChangeWrite) recover(ctx context.Context, row record.OutboxRow) (writeOutcome, error) {
	if w.id.MatchedSeq != 0 {
		return writeLanded, nil
	}
	events, err := w.r.dispatch.EventsAfter(ctx, row.Issue, w.id.ReadSeq)
	if err != nil {
		return writeOpen, fmt.Errorf("read the Dispatch events of %s after %d to settle its next change todo write %s: %w",
			row.Issue, w.id.ReadSeq, w.id.WriteID, err)
	}
	for _, raw := range events {
		change, err := intake.StatusChangeOf(raw)
		if err != nil {
			return writeOpen, fmt.Errorf("read a Dispatch event of %s after %d to settle its next change todo write %s: %w",
				row.Issue, w.id.ReadSeq, w.id.WriteID, err)
		}
		if change.WriteID == w.id.WriteID {
			return writeLanded, nil
		}
	}
	if len(events) == 0 {
		return writeOpen, nil
	}
	return writeDead, nil
}

// landed logs that the row's write is known to have landed, so the row finishes writing nothing
// more, whatever the issue shows now.
func (w *nextChangeWrite) landed(row record.OutboxRow) {
	w.r.log.Info("outbox next change's todo found its marked write landed and writes nothing more",
		"row", row.ID, "issue", row.Issue, "write_id", w.id.WriteID, "seq", w.id.ReadSeq)
}
