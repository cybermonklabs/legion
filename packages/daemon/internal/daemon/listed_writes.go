package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

// listedWrite reads the newest status change of the listed issue's event log up to the listing's sequence, and what
// that change's event showed of the issue besides the status.
func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue, decides bool) (*intake.StatusChange, intake.StatusWrite, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, intake.StatusWrite{}, nil
	}
	if !record.InWorkflow(recorded) && !decides {
		if listed.Status == recorded.Status {
			return nil, intake.StatusWrite{}, nil
		}
		if recorded.Phase != phase.Done || recorded.Status != record.DoneStatus {
			open, err := w.outOfWorkflowSource(ctx, recorded)
			if err != nil || !open {
				return nil, intake.StatusWrite{}, err
			}
		}
	}
	events, err := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.LastDispatchSeq)
	if err != nil {
		return nil, intake.StatusWrite{}, fmt.Errorf("read the event log of %s after %d from Dispatch for the write of the status its listing shows: %w",
			recorded.Key, recorded.LastDispatchSeq, err)
	}
	change, err := intake.NewestStatusChange(events, listed.Seq)
	if err != nil || change == nil {
		return change, intake.StatusWrite{}, err
	}
	return change, intake.StatusWriteIn(events, change.Seq), nil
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
