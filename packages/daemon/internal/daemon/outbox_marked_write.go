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

type nextChangeRule struct{ ordinaryRule }

type writeOutcome int

const (
	writeOpen writeOutcome = iota
	writeLanded
	writeDead
)

type markedStatusAttempt struct {
	r     *outbox
	rule  statusRowRule
	id    *record.StatusWriteID
	patch bool
}

func (w *markedStatusAttempt) send(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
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
		return false, fmt.Errorf("keep the identity of %s's %s write %s at sequence %d before sending it: %w",
			row.Issue, payload.Kind, attempt.WriteID, attempt.ReadSeq, err)
	}
	if !kept {
		w.r.log.Info("outbox next change's todo finished without writing: its row was dropped, or another lane leased it, before its marked write",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "write_id", attempt.WriteID, "seq", attempt.ReadSeq)
		return false, nil
	}
	w.id = &attempt
	var sent bool
	err := w.r.ownWrite(ctx, row, read, payload.Status, markedUnlanded, func() error {
		sent = true
		_, err := w.r.dispatch.SetStatusMarked(ctx, read, payload.Status, attempt.WriteID, attempt.KeyRound)
		return err
	})
	switch {
	case errors.Is(err, errOwnWriteFenced):
		return true, nil
	case !sent:
		return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s at sequence %d: %w",
			row.Issue, payload.Status, attempt.WriteID, attempt.ReadSeq, err)
	}
	return w.answer(ctx, row, payload, read, err)
}

func (w *markedStatusAttempt) first(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read *dispatch.Issue) (bool, error) {
	id, err := w.identity(ctx, row)
	if err != nil {
		return false, err
	}
	if id == nil {
		w.id = &record.StatusWriteID{WriteID: uuid.NewString(), Issue: row.Issue, OutboxRow: row.ID}
		return true, nil
	}
	w.id = id
	outcome, err := w.recover(ctx, row, w.id.ReadSeq)
	if err != nil {
		return false, err
	}
	switch outcome {
	case writeLanded:
		return false, nil
	case writeOpen:
		read.LastSeq = id.ReadSeq
		return true, nil
	default:
		return w.rule.stillWanted(ctx, w.r, row, payload, *read)
	}
}

func (w *markedStatusAttempt) answer(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue, err error) (bool, error) {
	if dispatch.NoRouteAtV2(err) {
		w.patch = true
		w.r.log.Info("outbox next change's todo met a Dispatch that does not serve the marked status write; the row writes on PATCH, with no UUID, for the rest of this run",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "write_id", w.id.WriteID, "seq", read.LastSeq)
		return w.settle(ctx, row, func() (bool, error) { return w.r.patchStatus(ctx, row, payload, read) })
	}
	switch dispatch.VerdictOf(err) {
	case dispatch.Landed:
		return false, nil
	case dispatch.Unsettled:
		return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s at sequence %d: the answer settles nothing, so the row's next run reads the events after that sequence before it writes: %v",
			row.Issue, payload.Status, w.id.WriteID, read.LastSeq, err)
	case dispatch.Committed:
		return w.settle(ctx, row, func() (bool, error) {
			return false, fmt.Errorf("set Dispatch issue %s to %s with its marked write %s at sequence %d: Dispatch committed part of the request and no event after that sequence shows the write yet: %v",
				row.Issue, payload.Status, w.id.WriteID, read.LastSeq, err)
		})
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Code == "ISSUE_CHANGED" {
		return w.settle(ctx, row, func() (bool, error) { return true, nil })
	}
	if errors.As(err, &refusal) && refusal.Code == dispatch.WriteIDTaken {
		outcome, readErr := w.recover(ctx, row, 0)
		if readErr != nil {
			return false, readErr
		}
		if outcome == writeLanded {
			return false, nil
		}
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

func markedUnlanded(err error) bool {
	if dispatch.NoRouteAtV2(err) {
		return true
	}
	var refusal *dispatch.Error
	return dispatch.VerdictOf(err) == dispatch.Refused && errors.As(err, &refusal) && refusal.Code != dispatch.IdempotencyKeyReused
}

func (w *markedStatusAttempt) settle(ctx context.Context, row record.OutboxRow, onOpen func() (bool, error)) (bool, error) {
	outcome, err := w.recover(ctx, row, w.id.ReadSeq)
	switch {
	case err != nil:
		return false, err
	case outcome == writeLanded:
		return false, nil
	case outcome == writeDead:
		return true, nil
	default:
		return onOpen()
	}
}

func (w *markedStatusAttempt) recover(ctx context.Context, row record.OutboxRow, after int64) (writeOutcome, error) {
	if w.id.MatchedSeq != 0 {
		w.landed(row)
		return writeLanded, nil
	}
	events, err := w.r.dispatch.EventsAfter(ctx, row.Issue, after)
	if err != nil {
		return writeOpen, fmt.Errorf("read the Dispatch events of %s after %d to settle its next change todo write %s: %w",
			row.Issue, after, w.id.WriteID, err)
	}
	for _, raw := range events {
		change, err := intake.StatusChangeOf(raw)
		if err != nil {
			return writeOpen, fmt.Errorf("read a Dispatch event of %s after %d to settle its next change todo write %s: %w",
				row.Issue, after, w.id.WriteID, err)
		}
		if change.WriteID == w.id.WriteID {
			w.landed(row)
			return writeLanded, nil
		}
	}
	if len(events) > 0 {
		return writeDead, nil
	}
	return writeOpen, nil
}

func (w *markedStatusAttempt) landed(row record.OutboxRow) {
	w.r.log.Info("outbox next change's todo found its marked write landed and writes nothing more",
		"row", row.ID, "kind", row.Kind, "issue", row.Issue, "write_id", w.id.WriteID, "seq", w.id.ReadSeq)
}

func (w *markedStatusAttempt) identity(ctx context.Context, row record.OutboxRow) (*record.StatusWriteID, error) {
	return store.ReadOnly(ctx, w.r.pool, "read the outbox status write identity", func(ctx context.Context, tx pgx.Tx) (*record.StatusWriteID, error) {
		return w.r.records.StatusWriteOfRow(ctx, tx, row.ID)
	})
}
