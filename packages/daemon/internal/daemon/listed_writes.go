package daemon

import (
	"context"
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

func canReadFold(recorded record.Issue, status string) bool {
	return status == record.DoneStatus && !claim.IsTreeRoot(recorded.Key, recorded.Tree)
}

type foldCloseReader interface {
	FoldCloseSequence(ctx context.Context, issue string) (sequence, revision int64, err error)
}

func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue, decides bool) (*intake.StatusChange, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, nil
	}
	fold := canReadFold(recorded, listed.Status)
	if !record.InWorkflow(recorded) && !decides && !fold {
		if listed.Status == recorded.Status {
			return nil, nil
		}
		if (recorded.Phase != phase.Done || recorded.Status != record.DoneStatus) && !record.VerificationParked(recorded) {
			return nil, nil
		}
	}
	if !decides && fold && recorded.Phase == phase.Done &&
		recorded.Status == record.DoneStatus && !record.OnNextChange(recorded) {
		// Dispatch can reopen and fold a locally settled child between listings.
		if reader, ok := w.dispatch.(foldCloseReader); ok {
			seq, revision, err := reader.FoldCloseSequence(ctx, recorded.Key)
			if err != nil && !dispatch.Missing(err) {
				return nil, fmt.Errorf("read the close receipt of %s from Dispatch: %w", recorded.Key, err)
			}
			if err == nil && revision >= listed.Seq {
				if seq <= recorded.LastDispatchSeq || seq > listed.Seq {
					return nil, nil
				}
				return &intake.StatusChange{Seq: seq, Changed: true, FoldedCloseSeq: seq}, nil
			}
		}
	}
	events, err := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.LastDispatchSeq)
	if err != nil {
		return nil, fmt.Errorf("read the event log of %s after %d from Dispatch for the write of the status its listing shows: %w",
			recorded.Key, recorded.LastDispatchSeq, err)
	}
	return intake.NewestStatusChange(events, listed.Seq)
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
