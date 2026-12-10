package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// staleTodoKeptLine is the line the workflow logs when a controller turn's todo reading of a
// closed member names the issue's own next change's todo write, which ended before the close, and
// the record keeps its close (keepStaleTodo).
const staleTodoKeptLine = "workflow: a controller turn's todo of a closed member is its own next change's stale todo write; the record keeps its close"

// consumedTodoKeptLine is the line the workflow logs when a controller turn's todo reading of a
// closed member carries no status change past the record's applied sequence, and the record keeps
// its close (keepStaleTodo).
const consumedTodoKeptLine = "workflow: a controller turn's todo of a closed member carries no status change past its record; the record keeps its close"

// unprovenTodoLine is the line the workflow logs when a controller turn's todo reading of a closed
// member proves nothing, so the mirror's todo holds the member's parent (keepStaleTodo).
const unprovenTodoLine = "workflow: a controller turn's todo of a closed member proves no stale write; the mirror's todo holds its parent"

// keepStaleTodo records, with the committed done kept, each of observed, the controller turn's
// readings, whose source (intake.IssueStatus.Source) proves its todo no reopen of the closed member
// it shows (keepStaleTodoReading). The mirror wrote every reading before this handler, so a reading
// left unrecorded stays newer than its record and holds the member's parent (record.ChildOpen,
// record.ClosedMemberTodo) at this pass and at every later one, until a later reading or event
// settles it. A reading with no source is left as it is.
func (e *Engine) keepStaleTodo(ctx context.Context, tx pgx.Tx, observed []intake.IssueStatus) error {
	for _, status := range observed {
		if status.Source == nil {
			continue
		}
		if err := e.keepStaleTodoReading(ctx, tx, status.Key, *status.Source); err != nil {
			return err
		}
	}
	return nil
}

// keepStaleTodoReading judges source, a todo reading of key and the newest status change of key's
// event log at or below it, against the record read in this transaction. The reading's sequence is
// V and the change's S. The record must still be a closed member that the reading is newer than
// (record.ClosedMemberTodo). The preparation read the whole log from sequence 0. Then, in this order:
//
//   - S at or below the record's applied sequence (consumedTodoSource): the reading carries no status
//     change the record has not decided on, and the record keeps its close;
//   - S above it: only the identity of the issue's own next change's todo write proves the change
//     stale (markedTodoWitness), and the record keeps its close;
//   - no change at all, a change past V, or no proof: nothing is recorded, and the mirror's todo
//     holds the member's parent.
//
// Keeping the close records the original reading (recordOwnWrite): its title, rank, priority,
// parent, labels' hand-over, sequence and the todo Dispatch shows, with committed status kept.
// For a listing, preparation also recovers the newest known links in the fetched events between
// its record's sequence and V. No such event means the links did not change and remain unknown on
// this reading. An unreadable links event makes the read inconclusive; a single-issue reading
// keeps its own links. recordOwnWrite takes known links before advancing the observation fence,
// so unseen link edits are not lost. The record then stands at V and later passes read the child
// closed, including after the marked event finds that fence (ownNextChangeWrite). A witnessed
// identity is matched at S, never V. Nothing here moves a status, re-admits the issue, or grants
// person-confirmation authority: the log proves only a consumed decision or the daemon's own write.
func (e *Engine) keepStaleTodoReading(ctx context.Context, tx pgx.Tx, key string, source intake.TodoSource) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	reading, change := source.Reading, source.Change
	if reading.Key != key || !record.ClosedMemberTodo(*issue, reading.Status, reading.Seq) || source.LinksAfter > issue.LastDispatchSeq {
		return nil
	}
	if change == nil || !change.Changed || change.Seq <= 0 || change.Seq > reading.Seq {
		e.logOnCommit(ctx, unprovenTodoLine, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq, "reason", "no status change at or below the reading")
		return nil
	}
	if consumedTodoSource(*issue, *change) {
		if err := e.recordOwnWrite(ctx, tx, *issue, reading); err != nil {
			return err
		}
		e.logOnCommit(ctx, consumedTodoKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq, "recorded", issue.LastDispatchSeq)
		return nil
	}
	id, err := e.markedTodoWitness(ctx, tx, *issue, *change)
	if err != nil {
		return err
	}
	if id == nil {
		e.logOnCommit(ctx, unprovenTodoLine, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq,
			"source_seq", change.Seq, "write", change.WriteID, "reason", "the change names no identity of the issue's own next change")
		return nil
	}
	reading.WriteID, reading.WriteSeq = change.WriteID, change.Seq
	if err := e.recordOwnWrite(ctx, tx, *issue, reading); err != nil {
		return err
	}
	if id.MatchedSeq == 0 {
		if err := e.store.MatchStatusWrite(ctx, tx, id.WriteID, change.Seq); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, staleTodoKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq, "write", id.WriteID,
		"recorded", issue.LastDispatchSeq)
	return nil
}

// consumedTodoSource says whether change, the newest status change at or below a todo reading of
// issue, is one the record has applied: its sequence is above zero and at or below the record's
// applied sequence, read in the transaction that decides (record.Issue.Outdates as of an event, the
// fence statusMoved spends a listing's proof by). The reading then shows the status the record took
// at that change, and every event after it up to the reading changed no status: a comment, a
// message or an edit. issue, still a member at phase done with the status done, keeps the decision
// its record already made. No identity is asked for here: the status repair retires a next change's
// identity once the record passed its write (record.Store.SweepStatusWrites), and the change it
// named is spent all the same.
func consumedTodoSource(issue record.Issue, change intake.StatusChange) bool {
	return issue.Outdates(record.EventSeq, change.Seq) && issue.Phase == phase.Done && issue.Status == record.DoneStatus
}

// markedTodoWitness is the identity that proves change, a status change of issue's event log past
// the record's applied sequence, the todo write of issue's own next change, and nil where nothing
// proves it: change carries a write id, the identity that id names is issue's
// (record.Store.StatusWriteByID), unmatched or matched at change's own sequence, and issue, read in
// this transaction, stands at phase done with the status done and no next change open.
//
// That proves the change ended before the close the record holds, from records alone. Only the start
// of a next change (StartNextChange) queues the row whose identity this is (record.NextChangeStatusRow),
// in the transaction that writes the change's generation into Issue.NextChange and the status todo.
// The marked event, applied or not, never moved the record: the consumer takes an event that names
// the identity with the record's status kept (ownNextChangeWrite), before any re-entry could read
// its todo. The record now stands at done with no change open, so a later transaction wrote that
// done, and between the start and that done either the change ended (endChange, or changeMerged at
// the merge), which stands the issue in verifying, where the close then commits, or a later
// generation replaced it through a write that clears the field and the status (enterChild, by
// ReenterChild or by adoption's todo), so the done is that later generation's. Re-admission clears
// the field too, but it makes the issue the root of a tree of its own with HandedOverFrom set, which
// record.ClosedMemberTodo refuses. Adoption of a member whose status is not todo, and a person's or
// the owning architect's done during an open change, leave the field set, and that reading holds.
func (e *Engine) markedTodoWitness(ctx context.Context, tx pgx.Tx, issue record.Issue, change intake.StatusChange) (*record.StatusWriteID, error) {
	if change.WriteID == "" || issue.Phase != phase.Done || issue.Status != record.DoneStatus || issue.NextChange != 0 {
		return nil, nil
	}
	id, err := e.store.StatusWriteByID(ctx, tx, change.WriteID)
	if err != nil || id == nil || id.Issue != issue.Key || id.ReadSeq >= change.Seq || id.MatchedSeq != 0 && id.MatchedSeq != change.Seq {
		return nil, err
	}
	return id, nil
}
