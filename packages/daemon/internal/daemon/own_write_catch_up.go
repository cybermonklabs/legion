package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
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
// transaction and the fact lock (readOwnWriteLog), and applies what it read (applyOwnWriteLog). A
// write whose writer in this daemon's registry still waits on Dispatch, a log the daemon could not
// read or decode, and a write the log still leaves pending answer an error, so the fact or the
// listing waits rather than passing over its event: a pending write's is
// intake.OwnWritePending.Wait, a RetryLater that is Waiting.
func (w *workflowRuntime) catchUpOwnWrites(ctx context.Context, key string, pending *intake.OwnWritePending,
	check func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error)) error {
	issues, last, err := w.readOwnWriteLog(ctx, key, pending)
	if err != nil {
		return err
	}
	return w.applyOwnWriteLog(ctx, key, pending, issues, last, check)
}

// readOwnWriteLog reads key's Dispatch event log after pending.Applied for catchUpOwnWrites, in one
// paged read (dispatch.Client.EventsAfter), and decodes it (decodeEventLog). It answers the issue
// facts of the log, in its order, and last, the highest sequence of any event the log holds, or
// pending.Applied for an empty log: an event the catch-up applies nothing of still shows the issue
// past a write's reading (intake.SettleOwnWrites). A write whose writer in this daemon's registry
// still waits on Dispatch reads nothing and answers pending.Wait. A read that fails answers the
// client's error, which is a *dispatch.EventLogError for a page of the log the client cannot read
// and a *dispatch.Error for Dispatch's refusal, and a log that does not decode answers
// decodeEventLog's *dispatch.EventLogError; each is wrapped in an error that names key.
func (w *workflowRuntime) readOwnWriteLog(ctx context.Context, key string, pending *intake.OwnWritePending) ([]intake.DispatchIssue, int64, error) {
	if pending.InFlight {
		return nil, 0, pending.Wait()
	}
	raw, err := w.dispatch.EventsAfter(ctx, key, pending.Applied)
	if err != nil {
		return nil, 0, fmt.Errorf("read the events of %s after %d to apply a status write it asked for before a later fact: %w", key, pending.Applied, err)
	}
	entries, err := decodeEventLog(w.dispatchProject, key, raw)
	if err != nil {
		return nil, 0, fmt.Errorf("decode the events of %s after %d before a later fact: %w", key, pending.Applied, err)
	}
	last := pending.Applied
	var issues []intake.DispatchIssue
	for _, entry := range entries {
		last = max(last, entry.seq)
		if entry.issue != nil {
			issues = append(issues, *entry.issue)
		}
	}
	return issues, last, nil
}

// applyOwnWriteLog is the rest of catchUpOwnWrites, over issues and last as readOwnWriteLog read
// them from key's event log. The log settles each such write whose outcome its writer never
// learned (intake.SettleOwnWrites): a write that never landed is dropped, and one that landed is
// applied as its event. Each issue event at or below pending.Through is then prepared as the
// consumer prepares an event (prepareIssueOn) and applied under its own id (ownWriteCatchUpID),
// which the issue's rows of earlier writes no longer hold up; the consumer's own delivery of it
// later is below the record's sequence and changes nothing. A write check still finds pending
// afterwards answers its Wait.
func (w *workflowRuntime) applyOwnWriteLog(ctx context.Context, key string, pending *intake.OwnWritePending, issues []intake.DispatchIssue, last int64,
	check func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error)) error {
	if err := intake.SettleOwnWrites(ctx, w.pool, key, pending.Applied, issues, last); err != nil {
		return fmt.Errorf("settle the status writes of %s from its event log: %w", key, err)
	}
	for _, event := range issues {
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

// eventLogEntry is one event of an issue's Dispatch event log as decodeEventLog reads it: its
// sequence and, for an issue event (intake.IsIssueEvent), the issue fact the Dispatch consumer
// decodes it to (intake.DecodeDispatchEvent). issue is nil for every other event, and for an issue
// event the consumer decodes to no issue fact.
type eventLogEntry struct {
	seq   int64
	issue *intake.DispatchIssue
}

// decodeEventLog reads log, the Dispatch event log of key, an issue of project, as
// dispatch.Client.EventsAfter serves it, into one entry for each event, oldest first. It decodes
// each issue event as the Dispatch consumer decodes it, and reads every other event for its
// sequence and type alone: the catch-up applies nothing of such an event, so its payload, whatever
// it holds, stops nothing, while its sequence still counts (readOwnWriteLog). An event whose
// sequence or type does not decode, and an issue event the consumer cannot decode, is a
// *dispatch.EventLogError naming the event's place in log (Event, from 1) and, where it was read,
// its sequence (Seq), as the client names an event of a page it cannot read, and no entry is
// answered.
func decodeEventLog(project, key string, log []json.RawMessage) ([]eventLogEntry, error) {
	entries := make([]eventLogEntry, 0, len(log))
	for i, raw := range log {
		var head struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("read event %d of %d of %s: %w", i+1, len(log), key, err)}
		}
		entry := eventLogEntry{seq: head.Seq}
		if intake.IsIssueEvent(head.Type) {
			fact, _, err := intake.DecodeDispatchEvent(project, key, raw)
			if err != nil {
				return nil, &dispatch.EventLogError{Event: i + 1, Seq: head.Seq,
					Err: fmt.Errorf("decode the %s event %d of %d of %s: %w", head.Type, i+1, len(log), key, err)}
			}
			if issue, ok := fact.(intake.DispatchIssue); ok {
				entry.issue = &issue
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// catchUpListedOwnWrites is catchUpOwnWrites for each issue of a listing that holds a status write
// a caller asked for whose event lies at or below the listing's sequence of it, unapplied
// (intake.PendingOwnWriteThrough): the listing carries no actor, so applied in that event's place
// it would make the request a person's. It answers the issues that hold any such write, which the
// listing's own transaction checks again (outsidePendingOwnWrites): an issue whose write's event
// still lies there unapplied is left out of admission's decision.
//
// A failed read of one issue's event log that is about that issue alone leaves that issue so, and
// the listing goes on: a log the daemon read and cannot decode, or a page of it the Dispatch client
// cannot read, each a *dispatch.EventLogError, and a 5xx of Dispatch for the read (a
// *dispatch.Error), which can be one log's alone: an ask event whose stored payload Dispatch cannot
// read answers 500 for its issue's log. The daemon logs one ERROR line that names the issue, and
// the event's place in the log and its sequence where the error names them, and decides nothing of
// the issue, whose row still lies at or below its listed sequence; the issue's next event, or the
// next listing, reads the log again. Without that, one issue's log would fail the whole listing:
// the boot would wait on it or stop (readinessAttempt), and every pass of a repository recovery
// would fail for every repository, until a person deleted the row. A write the catch-up leaves
// pending (a RetryLater) is logged at Info and left out the same way. Every other error fails the
// listing: a refusal of the read, which Dispatch makes for every request alike, so it says nothing
// of one issue; a failed read of the store; and a failed preparation or apply of an event.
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
		issueFacts, last, err := w.readOwnWriteLog(ctx, summary.Key, pending)
		var unreadable *dispatch.EventLogError
		var refusal *dispatch.Error
		switch {
		case errors.As(err, &unreadable):
			w.log.Error(unreadableOwnWriteLog, "issue", summary.Key, "event", unreadable.Event, "seq", unreadable.Seq, "error", err)
			continue
		case errors.As(err, &refusal) && refusal.Status >= http.StatusInternalServerError:
			w.log.Error(unreadableOwnWriteLog, "issue", summary.Key, "error", err)
			continue
		case err == nil:
			err = w.applyOwnWriteLog(ctx, summary.Key, pending, issueFacts, last, check)
		}
		if err != nil {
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

// unreadableOwnWriteLog is the ERROR line of a listing that leaves an issue out of admission's
// decision because the read of its Dispatch event log for its catch-up failed for that issue alone
// (catchUpListedOwnWrites).
const unreadableOwnWriteLog = "workflow: the listing leaves out of admission an issue whose Dispatch event log it could not read to apply a status write a caller asked for"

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
