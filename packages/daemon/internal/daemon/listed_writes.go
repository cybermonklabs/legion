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

func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue) (*intake.StatusChange, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, nil
	}
	fold := canReadFold(recorded, listed.Status)
	if !record.InWorkflow(recorded) && !fold {
		closing, err := w.closeRequestPending(ctx, recorded)
		if err != nil {
			return nil, err
		}
		// A child whose close the record took (ClosedOnChecksAt), or whose close request still
		// waits for Dispatch, can list at the status the record already holds after a person's
		// round trip away from that status and back: only its endpoint is in the listing, and its
		// away leg is in Dispatch's history alone. Comparing the two statuses cannot see that
		// move, so such a child reads its event log anyway: the actor of the newest change there
		// is the only thing that separates a person's round trip from the daemon's own echo.
		if listed.Status == recorded.Status && recorded.ClosedOnChecksAt == nil && !closing {
			return nil, nil
		}
		if !record.ClosedByItsRecord(recorded) && !record.VerificationParked(recorded) && !closing {
			return nil, nil
		}
	}
	if fold && recorded.Phase == phase.Done &&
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

// closeRequestPending states a record that finished its work while Dispatch has not closed it yet:
// it stands at phase done with neither done committed nor Dispatch's verified close taken, and its
// close request of this generation still waits in the outbox. That retained request stands in for
// the mark of a taken close, which no writer stamps before Dispatch's close arrives.
func (w *workflowRuntime) closeRequestPending(ctx context.Context, recorded record.Issue) (bool, error) {
	if recorded.Phase != phase.Done || recorded.Status == record.DoneStatus || recorded.ClosedOnChecksAt != nil {
		return false, nil
	}
	return store.ReadOnly(ctx, w.pool, "read the queued close request of "+recorded.Key, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return w.records.CloseRequestQueued(ctx, tx, recorded.Key, recorded.Generation)
	})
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
			return in && retryTakesLeftOut(left, records[summary.Key])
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

// retryTakesLeftOut states the issue the retry after the boot takes through admission again: the
// record is behind the sequence the listing showed, and either the listing owed it no reading of
// the workflow, or the record is in the workflow, or the record has finished with the issue.
// record.ClosedByItsRecord carries that last reading, the one record.ChildOpen reads, because a
// recorded status of done no longer says on its own that the daemon finished: a close on the
// issue's checks leaves the status the issue ended in until Dispatch's close arrives.
func retryTakesLeftOut(owed listedWriteOwed, recorded *record.Issue) bool {
	return recorded != nil && recorded.Behind(owed.seq) &&
		(!owed.inWorkflow || record.InWorkflow(*recorded) || record.ClosedByItsRecord(*recorded))
}
