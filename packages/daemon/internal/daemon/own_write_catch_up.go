package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ownWriteCatchUpID is the processed id of the issue event at seq of key that a catch-up of the
// status writes a caller asked for applied (catchUpOwnWrites), under catchUpSource: a second
// catch-up of the same event is a duplicate.
func ownWriteCatchUpID(key string, seq int64) string {
	return fmt.Sprintf("own-write-catch-up:%s:%d", key, seq)
}

// catchUpOwnWrites applies, in their order and through the fact path, the issue events of key that
// pending says a fact would otherwise pass over: the event of an earlier status write a caller
// asked for, which carries who asked, and every issue event before the fact past what the daemon
// applied (intake.PendingOwnWrite). Without it a later write's event, its route's own fact or the
// boot's actorless listing would apply first, take that write's row with no asker, and leave its
// event and its own fact below the record's sequence, dropped: a person's request would be lost,
// or made the controller's. pending is the first such write and check reads it again in a
// transaction of its own, as the fact or the listing reads it.
//
// It reads the issue's Dispatch event log once, after what the daemon applied, outside every
// transaction and the fact lock, and decodes each event as the Dispatch consumer decodes it
// (intake.DecodeDispatchEvent). The log settles each such write whose outcome its writer never
// learned (intake.SettleOwnWrites): a write that never landed is dropped, and one that landed is
// applied as its event. Each issue event below the fact is then prepared as the consumer prepares
// an event (prepareIssueOn) and applied under its own id (ownWriteCatchUpID), which the issue's
// rows of earlier writes no longer hold up; the consumer's own delivery of it later is below the
// record's sequence and changes nothing. A write whose writer in this daemon's registry still waits on
// Dispatch, an event the log cannot decode, and a write the log still leaves pending answer an
// error, so the fact or the listing waits rather than passing over its event: a pending write's
// is intake.OwnWritePending.Wait, a RetryLater that is Waiting.
func (w *workflowRuntime) catchUpOwnWrites(ctx context.Context, key string, pending *intake.OwnWritePending,
	check func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error)) error {
	if pending.InFlight {
		return pending.Wait()
	}
	raw, err := w.dispatch.EventsAfter(ctx, key, pending.Applied)
	if err != nil {
		return fmt.Errorf("read the events of %s after %d to apply a status write it asked for before a later fact: %w", key, pending.Applied, err)
	}
	last := pending.Applied
	var events []intake.DispatchIssue
	for _, encoded := range raw {
		var head struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(encoded, &head); err != nil {
			return fmt.Errorf("read an event of %s after %d: %w", key, pending.Applied, err)
		}
		last = max(last, head.Seq)
		fact, _, err := intake.DecodeDispatchEvent(w.dispatchProject, key, encoded)
		if err != nil {
			return fmt.Errorf("decode the event %d of %s (%s) before a later fact: %w", head.Seq, key, head.Type, err)
		}
		if event, ok := fact.(intake.DispatchIssue); ok {
			events = append(events, event)
		}
	}
	if err := intake.SettleOwnWrites(ctx, w.pool, key, pending.Applied, events, last); err != nil {
		return fmt.Errorf("settle the status writes of %s from its event log: %w", key, err)
	}
	for _, event := range events {
		if event.Seq > pending.Through {
			break
		}
		recorded, err := w.recordOf(ctx, key)
		if err != nil {
			return err
		}
		prepared, err := w.prepareIssueOn(ctx, event, recorded, true)
		if err != nil {
			return fmt.Errorf("prepare the event %d of %s before a later fact: %w", event.Seq, key, err)
		}
		if _, err := intake.ApplyFact(ctx, w.pool, catchUpSource, ownWriteCatchUpID(key, event.Seq), prepared, w.handlers...); err != nil {
			return fmt.Errorf("apply the event %d of %s before a later fact: %w", event.Seq, key, err)
		}
	}
	var again *intake.OwnWritePending
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		again, err = check(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("read the status writes of %s after its catch-up: %w", key, err)
	}
	if again != nil {
		return again.Wait()
	}
	return nil
}

// catchUpListedOwnWrites is catchUpOwnWrites for each issue of a listing that holds a status write
// a caller asked for whose event lies at or below the listing's sequence of it, unapplied
// (intake.PendingOwnWriteThrough): the listing carries no actor, so applied in that event's place
// it would make the request a person's. It answers the issues that hold any such write, which the
// listing's own transaction checks again (reconcileListing).
func (w *workflowRuntime) catchUpListedOwnWrites(ctx context.Context, issues []dispatch.IssueSummary) ([]string, error) {
	var held []string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = w.records.OwnWriteAskerIssues(ctx, tx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the issues with a status write a caller asked for: %w", err)
	}
	if len(held) == 0 {
		return nil, nil
	}
	slices.Sort(held)
	for _, summary := range issues {
		if _, found := slices.BinarySearch(held, summary.Key); !found {
			continue
		}
		check := func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error) {
			return intake.PendingOwnWriteThrough(ctx, tx, w.pool.InFlight(), summary.Key, summary.LastSeq)
		}
		var pending *intake.OwnWritePending
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pending, err = check(ctx, tx)
			return err
		}); err != nil {
			return nil, fmt.Errorf("read the status writes of %s before the listing: %w", summary.Key, err)
		}
		if pending == nil {
			continue
		}
		if err := w.catchUpOwnWrites(ctx, summary.Key, pending, check); err != nil {
			var later *intake.RetryLater
			if !errors.As(err, &later) {
				return nil, fmt.Errorf("apply the status write of %s it asked for before the listing: %w", summary.Key, err)
			}
			// The listing's own transaction leaves the issue out of admission's decision.
			w.log.Info("workflow: a listed issue's status write a caller asked for has not settled; its event applies when it arrives",
				"issue", summary.Key, "error", err)
		}
	}
	return held, nil
}

// outsidePendingOwnWrites is listed, but each issue of held, those holding a status write a caller
// asked for, whose such write's event still lies at or below its listed sequence unapplied
// (intake.PendingOwnWriteThrough), read under the listing's fact lock: the listing decides nothing
// of it, and the event that says who asked applies when it arrives.
func (w *workflowRuntime) outsidePendingOwnWrites(ctx context.Context, tx pgx.Tx, listed []intake.DispatchIssue, held []string) ([]intake.DispatchIssue, error) {
	if len(held) == 0 {
		return listed, nil
	}
	decided := make([]intake.DispatchIssue, 0, len(listed))
	for _, fact := range listed {
		if _, found := slices.BinarySearch(held, fact.Key); found {
			pending, err := intake.PendingOwnWriteThrough(ctx, tx, w.pool.InFlight(), fact.Key, fact.Seq)
			if err != nil {
				return nil, fmt.Errorf("read the status writes of %s under the listing: %w", fact.Key, err)
			}
			if pending != nil {
				w.log.Info("workflow: the listing decides nothing of an issue whose status write a caller asked for has not settled",
					"issue", fact.Key, "reading", pending.Row.ReadingSeq, "status", pending.Row.Status)
				continue
			}
		}
		decided = append(decided, fact)
	}
	return decided, nil
}
