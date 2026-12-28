package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) listedWriteLeftOut(key string, err error, reconcile, level bool) bool {
	if w.leftOutOfListing(key, err) {
		return true
	}
	var transient *dispatch.TransientError
	var answer *dispatch.Error
	if errors.As(err, &transient) || !errors.As(err, &answer) || answer.Status < http.StatusInternalServerError {
		return false
	}
	switch {
	case reconcile && level:
		w.log.Warn("workflow: the issue reconcile leaves out of admission a level issue whose Dispatch event log read Dispatch answered with a server error; it reads the issue again",
			"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	case reconcile:
		w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error; the issue reconcile reads it again",
			"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	default:
		w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error; the retry after the boot reads it again",
			"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	}
	return true
}

func (w *workflowRuntime) listedWrite(ctx context.Context, recorded *record.Issue, listed intake.DispatchIssue, decides bool) (*intake.StatusChange, int64, error) {
	change, events, read, err := w.listedChange(ctx, recorded, listed, decides)
	if err != nil || !listingReadmits(*recorded, listed) {
		return change, 0, err
	}
	if change == nil && (!read || recorded.DispatchStatus == "todo") {
		after := recorded.LastDispatchSeq
		if recorded.DispatchStatus == "todo" {
			after = 0
		}
		if events, err = w.listedEvents(ctx, *recorded, after); err != nil {
			return nil, 0, err
		}
	}
	moved, err := intake.NewestStatusChangeUpTo(events, listed.Seq)
	if err != nil || moved == nil || moved.Status != "todo" {
		return change, 0, err
	}
	return change, moved.Seq, nil
}

func listingReadmits(recorded record.Issue, listed intake.DispatchIssue) bool {
	if listed.Status != "todo" || recorded.StoppedBy != "" || !recorded.Behind(listed.Seq) {
		return false
	}
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return listed.HandedOver && recorded.Readmittable()
	}
	return recorded.Status != "todo" && !workflow.RunsNextChange(recorded)
}

func (w *workflowRuntime) listedChange(ctx context.Context, recorded *record.Issue, listed intake.DispatchIssue, decides bool) (*intake.StatusChange, []json.RawMessage, bool, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, nil, false, nil
	}
	var events []json.RawMessage
	read := false
	if recorded.StoppedBy != "" {
		after, err := w.unappliedTodoFrom(ctx, *recorded)
		if err != nil {
			return nil, nil, false, err
		}
		if events, err = w.listedEvents(ctx, *recorded, after); err != nil {
			return nil, nil, false, err
		}
		if err := w.applyStoppedTodo(ctx, recorded, events, listed.Seq); err != nil {
			return nil, nil, false, err
		}
		if !recorded.Behind(listed.Seq) {
			return nil, nil, false, nil
		}
		events = slices.DeleteFunc(events, func(raw json.RawMessage) bool {
			change, err := intake.StatusChangeOf(raw)
			return err == nil && change.Seq <= recorded.LastDispatchSeq
		})
		read = true
	}
	stoppedTodo := recorded.StoppedBy != "" && listed.Status == "todo"
	if !record.InWorkflow(*recorded) && !decides && !stoppedTodo {
		if listed.Status == recorded.Status {
			return nil, nil, false, nil
		}
		if (recorded.Phase != phase.Done || recorded.Status != record.DoneStatus) && !record.VerificationParked(*recorded) {
			open, err := w.outOfWorkflowSource(ctx, *recorded)
			if err != nil || !open {
				return nil, nil, false, err
			}
		}
	}
	if !read {
		var err error
		if events, err = w.listedEvents(ctx, *recorded, recorded.LastDispatchSeq); err != nil {
			return nil, nil, false, err
		}
	}
	change, err := intake.NewestStatusChange(events, listed.Seq)
	return change, events, true, err
}

func (w *workflowRuntime) applyStoppedTodo(ctx context.Context, recorded *record.Issue, events []json.RawMessage, upTo int64) error {
	for i, raw := range events {
		var head struct {
			Seq int64 `json:"seq"`
		}
		if json.Unmarshal(raw, &head) == nil && head.Seq > upTo {
			events = events[:i]
			break
		}
	}
	entries, err := decodeEventLog(w.dispatchProject, recorded.Key, events)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.issue == nil || !workflow.StoppedTodoEvent(*recorded, *entry.issue) {
			continue
		}
		prepared, err := w.prepareIssueOn(ctx, *entry.issue, recorded, true)
		if err != nil {
			return fmt.Errorf("prepare the todo %d of the stopped %s: %w", entry.seq, recorded.Key, err)
		}
		var later *intake.RetryLater
		if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(entry.id), prepared, w.handlers...); errors.As(err, &later) {
			w.log.Info("workflow: the todo of a stopped listed issue waits for its own status write to settle; its event applies when it arrives",
				"issue", recorded.Key, "seq", entry.seq, "error", err)
			return nil
		} else if err != nil {
			return fmt.Errorf("apply the todo %d of the stopped %s: %w", entry.seq, recorded.Key, err)
		}
		fresh, err := w.recordOf(ctx, recorded.Key)
		if err != nil {
			return err
		}
		if fresh != nil {
			*recorded = *fresh
		}
		w.log.Info("workflow: the listing applied the todo of a stopped issue from its Dispatch event log",
			"issue", recorded.Key, "seq", entry.seq, "event", entry.id, "stopped_by", recorded.StoppedBy)
		return nil
	}
	return nil
}

func (w *workflowRuntime) listedEvents(ctx context.Context, recorded record.Issue, after int64) ([]json.RawMessage, error) {
	events, err := w.dispatch.EventsAfter(ctx, recorded.Key, after)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after %d from Dispatch for the write of the status its listing shows: %w",
			recorded.Key, after, err)
	}
	return events, nil
}

func (w *workflowRuntime) unappliedTodoFrom(ctx context.Context, recorded record.Issue) (int64, error) {
	if recorded.DispatchStatus != "todo" || recorded.LastDispatchSeq <= 0 {
		return recorded.LastDispatchSeq, nil
	}
	var applied int64
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		applied, err = w.records.DispatchIssueApplied(ctx, tx, recorded.Key)
		return err
	}); err != nil {
		return 0, fmt.Errorf("read the last Dispatch event of %s its handlers applied: %w", recorded.Key, err)
	}
	if applied < recorded.LastDispatchSeq {
		return recorded.LastDispatchSeq - 1, nil
	}
	return recorded.LastDispatchSeq, nil
}

func (w *workflowRuntime) outOfWorkflowSource(ctx context.Context, recorded record.Issue) (bool, error) {
	var open bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = w.records.OpenStatusWrites(ctx, tx, recorded.Key, recorded.LastDispatchSeq)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the open status writes of %s: %w", recorded.Key, err)
	}
	return open, nil
}

func (w *workflowRuntime) personsMoveDecide(ctx context.Context, records map[string]*record.Issue, scope []dispatch.IssueSummary) (map[string]bool, error) {
	var behind []record.Issue
	for _, summary := range scope {
		if recorded := records[summary.Key]; recorded != nil && !record.InWorkflow(*recorded) && recorded.Behind(summary.LastSeq) {
			behind = append(behind, *recorded)
		}
	}
	if len(behind) == 0 {
		return nil, nil
	}
	var decides map[string]bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		decides, err = w.engine.PersonsMoveDecideOf(ctx, tx, behind)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read whose move decides of the listing's recorded issues out of the workflow: %w", err)
	}
	return decides, nil
}

type listedWriteOwed struct {
	seq        int64
	inWorkflow bool
}

func (w *workflowRuntime) oweListedWrites(owed map[string]listedWriteOwed) {
	w.listedWritesMu.Lock()
	defer w.listedWritesMu.Unlock()
	w.listedWritesOwed = owed
	w.flowReasonVersion.Add(1)
}

func (w *workflowRuntime) owesListedWrites() bool {
	w.listedWritesMu.Lock()
	defer w.listedWritesMu.Unlock()
	return len(w.listedWritesOwed) != 0
}

func (w *workflowRuntime) retryListedWritesOnce(ctx context.Context) {
	w.listedWritesMu.Lock()
	owed := w.listedWritesOwed
	w.listedWritesMu.Unlock()
	if len(owed) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(owed))
	attempt, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	issues, err := w.dispatch.ListIssues(attempt, w.dispatchProject, nil)
	var leftOut map[string]listedWriteOwed
	if err == nil {
		_, leftOut, err = w.reconcileListing(attempt, issues, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
			left, in := owed[summary.Key]
			recorded := records[summary.Key]
			return in && recorded != nil && recorded.Behind(left.seq) &&
				(!left.inWorkflow || record.InWorkflow(*recorded) || recorded.Phase == phase.Done && recorded.Status == record.DoneStatus)
		}, false, nil)
	}
	if err != nil {
		w.log.Warn("workflow: the retry after the boot read none of the issues a listing left out of admission; it reads them again",
			"issues", keys, "error", err)
		return
	}
	w.oweListedWrites(leftOut)
	w.log.Info("workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again",
		"issues", keys, "leftOut", slices.Sorted(maps.Keys(leftOut)))
}
