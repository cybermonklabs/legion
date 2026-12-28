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

func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue, decides bool) (*intake.StatusChange, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, nil
	}
	if !record.InWorkflow(recorded) && !decides {
		// A child the daemon closed on its checks keeps the status it ended in until Dispatch's
		// close arrives, so a person's round trip away from that status and back lists at the
		// status the record already holds, with only its endpoint in the listing and its away leg
		// in Dispatch's history alone. Comparing the two statuses cannot see that move, so such a
		// child reads its event log anyway: the actor of the newest change there is the only thing
		// that separates a person's round trip from the daemon's own echo of the ending status.
		if listed.Status == recorded.Status && recorded.ClosedOnChecksAt == nil {
			return nil, nil
		}
		if !record.ClosedByItsRecord(recorded) && !record.VerificationParked(recorded) {
			return nil, nil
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
