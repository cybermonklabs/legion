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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// listedWriteLeftOut says whether err, the failure of the read listedWrite makes for a recorded
// issue of a listing, leaves that issue out of the listing's admission, and logs the Error line
// that says so: an event log of the issue the daemon cannot read (leftOutOfListing, whose line it
// is), or a 5xx Dispatch answered the read with, coded or not. A 5xx can be about that one issue's
// log (an ask event whose stored payload Dispatch cannot read answers 500 for that log alone), and
// it can be an outage of Dispatch's database, which answers every read of the events route with a
// coded 500 INTERNAL. Either way the listing goes on with the other summaries, and the retry after
// the boot reads the issue again (retryListedWritesOnce), so a summary only the listing shows, a
// person's todo among them, is not lost to an outage that began after the listing. Every other
// failure says nothing about the one issue and fails the listing: a transport failure, which is
// no answer at all (dispatch.TransientError), every 4xx, which the events route answers for every
// request alike (the label setter's read in reconcileListing says which), and every failure that is
// no answer of Dispatch's. The boot then reads again where it waits the failure out
// (readinessAttempt), and a pass of the retry tries again on its backoff.
func (w *workflowRuntime) listedWriteLeftOut(key string, err error) bool {
	if w.leftOutOfListing(key, err) {
		return true
	}
	var transient *dispatch.TransientError
	var answer *dispatch.Error
	if errors.As(err, &transient) || !errors.As(err, &answer) || answer.Status < http.StatusInternalServerError {
		return false
	}
	w.log.Error("workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error; the retry after the boot reads it again",
		"issue", key, "status", answer.Status, "code", answer.Code, "error", err)
	return true
}

const unprovedListedCloseSourceLine = "workflow: the listing's prepared close source proves no newer reading. The listing reads the status change separately"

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
// this reads the log. Only the newest change at or below the listing's sequence gives the fact its
// author, never the newest event of another kind or a change after the listing; with no change
// there, the fact has none. A change committed after the listing is never taken: the listing does
// not show it, and its own event comes to the consumer in its turn.
//
// A newer listing of an issue still in the workflow reads the log even when its status matches
// the record or no marked write is open: the record can commit a close before admission applies
// the prepared fact. Outside the workflow, only a different listed status needs the source, and
// only for a committed done/done record or an open marked-write identity
// (record.Store.OpenStatusWrites). Equal or older sequenced listings read no log.
//
// EventsAfter reads after recorded.LastDispatchSeq through the log's current end,
// outside intake transactions. NewestStatusChange bounds the selected status change by
// listed.Seq, not the network read. Comments, messages and claims can advance the log without
// advancing recorded.LastDispatchSeq, adding a paged walk for an in-workflow issue at boot or
// retry. A page the client cannot read, or an event the daemon cannot decode at or below
// the listing's sequence, is a *dispatch.EventLogError; listedWriteLeftOut says what the
// listing does with each failure.
//
// Where recorded is a closed member and listed a newer reading of it (record.ClosedMemberReading),
// listedWrite also builds that reading's source from the same events (readingSource), with no
// further read: the change above, and the newest links those events name. reconcileListing hands
// the workflow that source while admission holds the listing's summary, before admission's pass
// judges the member's parent (workflow.Engine.KeepListedClosedReadings). Events that prove no
// source give none, with a Warn naming the issue, and the listing goes on with the change alone.
// A selected close's proof failure also warns and falls through to the ordinary after-record
// movement read. Dispatch read failures retain their types for listedWriteLeftOut.
func (w *workflowRuntime) listedWrite(ctx context.Context, recorded record.Issue, listed intake.DispatchIssue) (*intake.StatusChange, *intake.ReadingSource, error) {
	if !recorded.Behind(listed.Seq) {
		return nil, nil, nil
	}
	if source, selected, err := workflow.PreparedCloseSource(ctx, recorded.Key); selected {
		if err == nil {
			// A from-zero proof can find an already applied status source. It supplies coverage for
			// the close, not new movement or another match of a marked write.
			if source != nil && source.Change != nil && recorded.Behind(source.Change.Seq) {
				return source.Change, nil, nil
			}
			return nil, nil, nil
		}
		var eventLog *dispatch.EventLogError
		var transient *dispatch.TransientError
		var answer *dispatch.Error
		if errors.As(err, &eventLog) || errors.As(err, &transient) || errors.As(err, &answer) {
			return nil, nil, err
		}
		w.log.Warn(unprovedListedCloseSourceLine,
			"issue", recorded.Key, "seq", listed.Seq, "recorded", recorded.LastDispatchSeq, "error", err)
	}
	inWorkflow := record.InWorkflow(recorded)
	if !inWorkflow && listed.Status == recorded.Status {
		return nil, nil, nil
	}
	if !inWorkflow && (recorded.Phase != phase.Done || recorded.Status != record.DoneStatus) {
		var open bool
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			open, err = w.records.OpenStatusWrites(ctx, tx, recorded.Key, recorded.LastDispatchSeq)
			return err
		}); err != nil {
			return nil, nil, fmt.Errorf("read the open status writes of %s: %w", recorded.Key, err)
		}
		if !open {
			return nil, nil, nil
		}
	}
	events, err := w.dispatch.EventsAfter(ctx, recorded.Key, recorded.LastDispatchSeq)
	if err != nil {
		return nil, nil, fmt.Errorf("read the event log of %s after %d from Dispatch for the write of the status its listing shows: %w",
			recorded.Key, recorded.LastDispatchSeq, err)
	}
	change, err := intake.NewestStatusChange(events, listed.Seq)
	if err != nil || !record.ClosedMemberReading(recorded, listed.Status, listed.Seq) {
		return change, nil, err
	}
	source, err := w.readingSource(listed, recorded.LastDispatchSeq, events)
	if err != nil {
		w.log.Warn("workflow: the listing's read of a closed member's event log proves no source of its newer reading; the reading holds its parent until a later one is proven",
			"issue", recorded.Key, "seq", listed.Seq, "recorded", recorded.LastDispatchSeq, "error", err)
	}
	return change, source, nil
}

// listedWriteFact adds only the authority the newest unapplied status change supplies, and
// answers the source listedWrite built of a closed member's newer reading, nil for none.
func (w *workflowRuntime) listedWriteFact(ctx context.Context, recorded record.Issue, fact intake.DispatchIssue) (intake.DispatchIssue, *intake.ReadingSource, error) {
	change, source, err := w.listedWrite(ctx, recorded, fact)
	if err != nil {
		return fact, nil, err
	}
	if change != nil {
		fact.DaemonActor = change.DaemonActor
		if change.Actor.Person() {
			fact.StatusMoveSeq = change.Seq
		}
		if change.WriteID != "" {
			fact.WriteID, fact.WriteSeq = change.WriteID, change.Seq
		}
	}
	return fact, source, nil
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
// workflow (record.InWorkflow) since the listing left it out, parked or handed over among them,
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
		}, false)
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
