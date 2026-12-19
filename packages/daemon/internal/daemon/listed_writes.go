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

// listedWriteLeftOut says whether err, the failure of the read listedWrite makes for a recorded
// issue of a listing, leaves that issue out of the listing's admission, and logs the line that says
// so: an event log of the issue the daemon cannot read (leftOutOfListing, whose line it is), or a
// 5xx Dispatch answered the read with, coded or not. A 5xx can be about that one issue's log (an
// ask event whose stored payload Dispatch cannot read answers 500 for that log alone), and it can be
// an outage of Dispatch's database, which answers every read of the events route with a coded 500
// INTERNAL. Either way the listing goes on with the other summaries, and its caller reads the issue
// again: the retry after the boot for the boot's listing and its own passes
// (retryListedWritesOnce), and the issue reconcile for its own reads, which owe the issue
// (reconcileIssues). So a summary only the listing shows, a person's todo among them, is not lost
// to an outage that began after the listing. The 5xx is logged at Error, but at Warn for a record
// the issue reconcile found level (level): such a summary moves nothing an event would move, the
// reconcile reads it again on its own backoff, and an Error at each of those passes would page on
// a rename. Every other failure says nothing about the one issue and fails the listing: a transport
// failure, which is no answer at all (dispatch.TransientError), every 4xx, which the events route
// answers for every request alike (the label setter's read in reconcileListing says which), and
// every failure that is no answer of Dispatch's. The boot then reads again where it waits the
// failure out (readinessAttempt), and a pass of the retry or of the issue reconcile tries again on
// its backoff.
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

// listedWrite is the status change the fact of recorded's listing, listed, takes its write id
// and its author from to admission: the newest status change of the issue's Dispatch event log
// after the record's sequence and at or below the listing's (intake.NewestStatusChange;
// intake.ListedIssue sets the fact's sequence to the summary's LastSeq), nil for none. Its WriteID
// is the UUID of the write that made it, "" where it carries none, and its Seq the sequence of
// that status event, which the fact carries as its WriteSeq. A next change's own todo write
// carries one (workflow's ownNextChangeWrite), so the engine then takes the listed todo as it
// takes that write's event: with no move, and the identity matched at the write's sequence. A
// route's todo, a person's status, and a write that never landed carry none, so the listing
// applies them as any status it shows. Its DaemonActor says whether the daemon made that change
// (intake.StatusChange.DaemonActor), which the fact carries whatever its WriteID, so the engine
// takes the listed status as it takes that change's own event: a phase status the daemon wrote
// before a close the record holds committed keeps the close (workflow's echoUnderClose), and a
// person's change carries no daemon author and applies. A person's change also gives the fact its
// Seq as StatusMoveSeq, the proof of a move the engine takes only while the record has not applied
// that change when the fact applies (workflow's statusMoved), since the consumer can apply it while
// this reads the log, and its person as PersonActor (intake.StatusChange.Person), as the change's
// own event names who asked. Only the newest change at or below the listing's sequence gives the
// fact its author, never the newest event of another kind or a change after the listing; with no
// change there, the fact has none. A change committed after the listing is never taken: the
// listing does not show it, and its own event comes to the consumer in its turn.
//
// A newer listing of an issue still in the workflow reads the log even when its status matches
// the record or no marked write is open: the record can commit a close before admission applies
// the prepared fact. Outside the workflow, a record whose move does what it does by who made it
// (decides, which the listing reads once for all its records: personsMoveDecide) reads the log
// whatever status the listing shows. Any other record outside the workflow needs the source only
// for a different listed status, and only for a committed done/done record or an open
// marked-write identity (record.Store.OpenStatusWrites). Equal or older sequenced listings read no
// log.
//
// EventsAfter reads after recorded.LastDispatchSeq through the log's current end,
// outside intake transactions. NewestStatusChange bounds the selected status change by
// listed.Seq, not the network read. Comments, messages and claims can advance the log without
// advancing recorded.LastDispatchSeq, adding a paged walk for an in-workflow issue at boot or
// retry. A page the client cannot read, or an event the daemon cannot decode at or below
// the listing's sequence, is a *dispatch.EventLogError; listedWriteLeftOut says what the
// listing does with each failure.
func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue, decides bool) (*intake.StatusChange, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, nil
	}
	if !record.InWorkflow(recorded) && !decides {
		if listed.Status == recorded.Status {
			return nil, nil
		}
		if recorded.Phase != phase.Done || recorded.Status != record.DoneStatus {
			open, err := w.outOfWorkflowSource(ctx, recorded)
			if err != nil || !open {
				return nil, err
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

// listedTodo is the status change that made listed, an unrecorded todo child of the listing, todo:
// the newest status change of its Dispatch event log at or below the listing's sequence, read from
// the log's start (intake.NewestStatusChange), nil for none, and, where a session Dispatch did not
// judge made it, the status the child stood at before it (intake.StatusTransitionAt). Its writer,
// its status_rights and that status are what the engine records the child by (workflow's
// childWriteTaken), as it records it by those of its todo's own event. A page the client cannot
// read, or an event the daemon cannot decode or place at or below the listing's sequence, is a
// *dispatch.EventLogError, which leaves the issue out of admission's decision (leftOutOfListing).
func (w *workflowRuntime) listedTodo(ctx context.Context, listed intake.DispatchIssue) (*intake.StatusChange, string, error) {
	events, err := w.dispatch.EventsAfter(ctx, listed.Key, 0)
	if err != nil {
		return nil, "", fmt.Errorf("read the event log of %s from Dispatch for who set it todo: %w", listed.Key, err)
	}
	change, err := intake.NewestStatusChange(events, listed.Seq)
	if err != nil || change == nil || change.Session() == "" || change.StatusRights {
		return change, "", err
	}
	before, _, err := intake.StatusTransitionAt(events, change.Seq, listed.Status)
	if err != nil {
		return nil, "", &dispatch.EventLogError{Seq: change.Seq, Err: fmt.Errorf("read the status %s stood at before event %d: %w", listed.Key, change.Seq, err)}
	}
	return change, before, nil
}

// outOfWorkflowSource says whether the listing of recorded, outside the workflow and showing
// another status than its record, needs the status source that listedWrite reads where no move of
// recorded does what it does by who made it: where a marked write's identity is open.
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

// personsMoveDecide is, true by key, whether a move of each recorded issue of scope, out of the
// workflow and behind its summary, does what it does by who made it
// (workflow.Engine.PersonsMoveDecideOf), in one read-only transaction for the whole listing, for
// listedWrite's decides.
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

// listedWriteOwed is what the retry after the boot owes a recorded issue a listing left out
// (listedWriteLeftOut): seq is the sequence of the summary it left out, and inWorkflow whether the
// issue's record stood in the workflow (record.InWorkflow) when it did.
type listedWriteOwed struct {
	seq        int64
	inWorkflow bool
}

// oweListedWrites sets what the retry after the boot owes to owed, the recorded issues a listing
// that committed left out (reconcileListing): the boot's listing's, and those of each pass of the
// retry that committed, which takes up every issue owed before it.
func (w *workflowRuntime) oweListedWrites(owed map[string]listedWriteOwed) {
	w.listedWritesMu.Lock()
	defer w.listedWritesMu.Unlock()
	w.listedWritesOwed = owed
}

// owesListedWrites says whether the retry after the boot owes any issue a read: the cause of the
// refresher's eighth job (refreshRepositories).
func (w *workflowRuntime) owesListedWrites() bool {
	w.listedWritesMu.Lock()
	defer w.listedWritesMu.Unlock()
	return len(w.listedWritesOwed) != 0
}

// retryListedWritesOnce is the refresher's eighth job, the retry the daemon owns of each recorded
// issue a listing left out of admission on a read of the write of its listed status that failed on
// Dispatch's side (listedWriteLeftOut). The boot's listing leaves such an issue out, and a pass of
// this retry can leave it out again; without the retry, its record and its identity would stand
// untouched until its next event, and a summary only the listing shows would be lost.
//
// A pass is one read of Dispatch's project listing, applied as a recovery's listing is
// (reconcileListing, boot false), scoped to the summaries of the issues still owed, whose write
// each summary's preparation reads again (listedWrite). An issue owed no longer is passed over:
// one the workflow no longer records, one whose record has applied a fact at or past the sequence
// of the summary left out, which then holds all that summary showed, and one that has left the
// workflow (record.InWorkflow) since the listing left it out, a parked one among them,
// unless its record stands closed, at phase done with status done (record.DoneStatus). A close
// moves no applied sequence, so one that commits after the listing left the issue out keeps the
// issue owed while its record is behind that summary: the preparation reads its log as a closed
// record's, a person's move only that log holds applies (workflow's statusMoved), and the daemon's
// own echo keeps the close (workflow's echoUnderClose). An issue whose read fails on Dispatch's
// side again is left out again, with the listing's line; one whose write the listing prepared goes
// through admission as the boot's listing would apply it. A pass that commits leaves owed only the
// issues it left out again (oweListedWrites). A listing that fails is logged here, and every issue
// stays owed.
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
