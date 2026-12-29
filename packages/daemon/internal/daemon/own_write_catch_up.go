package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func ownWriteCatchUpID(key string, seq int64) string {
	return fmt.Sprintf("own-write-catch-up:%s:%d", key, seq)
}

func (w *workflowRuntime) catchUpOwnWrites(ctx context.Context, key string, pending *intake.OwnWritePending,
	check func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error)) error {
	if handled, err := w.catchUpIndependentOwnWrites(ctx, key, pending); handled || err != nil {
		if err != nil {
			return err
		}
		return w.checkOwnWriteCatchUp(ctx, key, check)
	}
	issues, last, err := w.readOwnWriteLog(ctx, key, pending)
	if err != nil {
		return err
	}
	return w.applyOwnWriteLog(ctx, key, pending, issues, last, check)
}

func (w *workflowRuntime) catchUpIndependentOwnWrites(ctx context.Context, key string, pending *intake.OwnWritePending) (bool, error) {
	if pending.InFlight {
		return true, pending.Wait()
	}
	if w.taskIssues == nil {
		return false, nil
	}
	local, err := w.recordOf(ctx, key)
	if err != nil || !recordedIndependentRoot(local, w.dispatchProject) {
		return false, err
	}
	snapshot, err := w.taskIssues.client.WorkflowSnapshot(ctx, key)
	if err != nil {
		return false, err
	}
	if snapshot.Revision < pending.Through {
		return false, fmt.Errorf("workflow of %s is at revision %d, need at least %d", key, snapshot.Revision, pending.Through)
	}
	return w.taskIssues.catchUpIndependentRoot(ctx, snapshot, snapshot.Revision)
}

func (w *workflowRuntime) checkOwnWriteCatchUp(ctx context.Context, key string,
	check func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error)) error {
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

func (w *workflowRuntime) catchUpPendingOwnWrite(ctx context.Context, issue intake.DispatchIssue) error {
	var pending *intake.OwnWritePending
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = intake.PendingOwnWrite(ctx, tx, w.pool.InFlight(), issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the status writes of %s: %w", issue.Key, err)
	}
	if pending == nil {
		return nil
	}
	return w.catchUpOwnWrites(ctx, issue.Key, pending, func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error) {
		return intake.PendingOwnWrite(ctx, tx, w.pool.InFlight(), issue)
	})
}

func (w *workflowRuntime) readOwnWriteLog(ctx context.Context, key string, pending *intake.OwnWritePending) ([]intake.DispatchIssue, int64, error) {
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
	return w.checkOwnWriteCatchUp(ctx, key, check)
}

type eventLogEntry struct {
	id    int64
	seq   int64
	issue *intake.DispatchIssue
}

func decodeEventLog(project, key string, log []json.RawMessage) ([]eventLogEntry, error) {
	entries := make([]eventLogEntry, 0, len(log))
	for i, raw := range log {
		var head struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("read event %d of %d of %s: %w", i+1, len(log), key, err)}
		}
		entry := eventLogEntry{id: head.ID, seq: head.Seq}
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
		handled, err := w.catchUpIndependentOwnWrites(ctx, summary.Key, pending)
		var issueFacts []intake.DispatchIssue
		var last int64
		if !handled && err == nil {
			issueFacts, last, err = w.readOwnWriteLog(ctx, summary.Key, pending)
		}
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
			if handled {
				err = w.checkOwnWriteCatchUp(ctx, summary.Key, check)
			} else {
				err = w.applyOwnWriteLog(ctx, summary.Key, pending, issueFacts, last, check)
			}
		}
		if err != nil {
			var later *intake.RetryLater
			if !errors.As(err, &later) && !errors.Is(err, errTaskRootHistoryPending) {
				return nil, fmt.Errorf("apply the status write of %s it asked for before the listing: %w", summary.Key, err)
			}
			w.log.Info("workflow: a listed issue's status write a caller asked for has not settled; its event applies when it arrives",
				"issue", summary.Key, "error", err)
		}
	}
	return held, nil
}

const unreadableOwnWriteLog = "workflow: the listing leaves out of admission an issue whose Dispatch event log it could not read to apply a status write a caller asked for"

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
