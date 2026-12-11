package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// staleTodoKeptLine is the line the workflow logs when a todo reading of a closed member names the
// issue's own next change's todo write, which ended before the close, and the record keeps its
// close (keepClosedReading).
const staleTodoKeptLine = "workflow: a todo reading of a closed member is its own next change's stale todo write; the record keeps its close"

// consumedTodoKeptLine is the line the workflow logs when a todo reading of a closed member carries
// no status change past the record's applied sequence, and the record keeps its close
// (keepClosedReading).
const consumedTodoKeptLine = "workflow: a todo reading of a closed member carries no status change past its record; the record keeps its close"

// unprovenTodoLine is the line the workflow logs when a todo reading of a closed member proves
// nothing, so the mirror's todo holds the member's parent (keepClosedReading).
const unprovenTodoLine = "workflow: a todo reading of a closed member proves no stale write; the mirror's todo holds its parent"

// staleReadingLine reports a reading that the current mirror has already passed.
const staleReadingLine = "workflow: a reading of a closed member is older than its mirror. The reading is not recorded"

// unprovenReadingLine reports a reading whose bounded log proves no actual status change.
const unprovenReadingLine = "workflow: a reading of a closed member has inconclusive status proof. The reading is not recorded"

// consumedReadingKeptLine reports a non-todo reading whose status change the record already took.
const consumedReadingKeptLine = "workflow: a reading of a closed member carries no status change past its record. The record keeps its close"

// phaseEchoReadingKeptLine reports a non-todo reading of the daemon's own phase echo.
const phaseEchoReadingKeptLine = "workflow: a reading of a closed member is the daemon's own phase echo. The record keeps its close"

// reopenedReadingLine reports a newer non-todo status that the record must leave open.
const reopenedReadingLine = "workflow: a newer status of a closed member is a reopen that holds its parent"

// keepClosedReadings records each of observed whose source proves no reopen of the closed member
// it shows, with committed done kept (keepClosedReading). The mirror wrote every reading first.
// A reading left unrecorded stays newer than its record and holds the parent (record.ChildOpen,
// record.ClosedMemberReading) until a later reading or event settles it. A reading with no source
// is left as it is.
func (e *Engine) keepClosedReadings(ctx context.Context, tx pgx.Tx, observed []intake.IssueStatus) error {
	for _, status := range observed {
		if status.Source == nil {
			continue
		}
		if err := e.keepClosedReading(ctx, tx, status.Key, *status.Source); err != nil {
			return err
		}
	}
	return nil
}

// KeepListedClosedReadings judges each of sources with keepClosedReading, in listing order. Each
// is the source of a boot or retry listing's newer reading of a closed member, which the listing
// built from its own read of the member's event log after the record's sequence (the daemon's
// listedWrite). The listing calls it in its own transaction, after the mirror has taken every
// summary and while the Dispatch consumer is behind the stream, when admission holds each summary
// its record is behind; admission's pass in that same transaction then judges each member's parent
// from the mirror. A reading the source proves is recorded first, with committed done kept, so the
// pass reads the member closed, and the reading's own event, once the consumer applies it, is
// outdated by the recorded observation. A source that proves nothing records nothing, and its
// newer reading holds the parent.
func (e *Engine) KeepListedClosedReadings(ctx context.Context, tx pgx.Tx, sources []intake.ReadingSource) error {
	for _, source := range sources {
		if err := e.keepClosedReading(ctx, tx, source.Reading.Key, source); err != nil {
			return err
		}
	}
	return nil
}

// keepClosedReading judges source against the record and mirror read in this transaction. The
// source is a controller turn's (keepClosedReadings), a close's own prepared one (consumeClose) or
// a held listing's (KeepListedClosedReadings), so its lines name no route.
// The reading stands at V and its newest status change at S. The record must still be a closed
// member behind V (record.ClosedMemberReading), with no gap in prepared link coverage.
// A mirror past V makes the reading stale, and a source that proves nothing (provenSource) is
// inconclusive: neither records anything. A nil Change alone proves nothing; only the reader's
// certification of a complete interval with no status change does.
//
// A consumed source keeps committed done (consumedReading): S at or below the record's sequence
// (consumedSource), or a certified interval (LinksAfter, V] with no status change, whose newest
// status change is then at or below that sequence too.
// Above that sequence, todo needs the exact next-change witness (markedTodoWitness).
// A non-todo status keeps done only for the daemon's own phase echo (echoUnderClose).
// Every other newer non-todo status is a reopen that holds the parent.
//
// Keeping the close records the original reading (recordOwnWrite): its title, rank, priority,
// parent, labels' hand-over, sequence and the status Dispatch shows, with committed status kept.
// For a listing, preparation also recovers the newest known links in the fetched events between
// its record's sequence and V. No such event means the links did not change and remain unknown on
// this reading. An unreadable links event makes the read inconclusive; a single-issue reading
// keeps its own links. recordOwnWrite takes known links before advancing the observation fence,
// so unseen link edits are not lost. The record then stands at V. Later passes read the child
// closed and need no source read for it, including after a marked event finds that fence
// (ownNextChangeWrite). A witnessed identity is matched at S, never V. Nothing here moves a status,
// re-admits the issue, or grants person-confirmation authority.
func (e *Engine) keepClosedReading(ctx context.Context, tx pgx.Tx, key string, source intake.ReadingSource) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	reading, change := source.Reading, source.Change
	if reading.Key != key || !record.ClosedMemberReading(*issue, reading.Status, reading.Seq) || source.LinksAfter > issue.LastDispatchSeq {
		return nil
	}
	mirrors, err := e.store.DispatchIssuesOf(ctx, tx, []string{key})
	if err != nil {
		return err
	}
	if mirror := ownMirror(mirrors, key); mirror.Seq > reading.Seq {
		e.warnOnCommit(ctx, staleReadingLine, "issue", key, "seq", reading.Seq, "mirror_seq", mirror.Seq)
		return nil
	}
	unproven := unprovenReadingLine
	if reading.Status == "todo" {
		unproven = unprovenTodoLine
	}
	if !provenSource(source) {
		e.warnOnCommit(ctx, unproven, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq, "reason", "no status change at or below the reading")
		return nil
	}
	if consumedReading(*issue, source) {
		if kept, err := e.recordClosedSource(ctx, tx, *issue, source); err != nil || !kept {
			return err
		}
		line := consumedReadingKeptLine
		if reading.Status == "todo" {
			line = consumedTodoKeptLine
		}
		attrs := []any{"issue", key, "seq", reading.Seq}
		if change != nil {
			attrs = append(attrs, "source_seq", change.Seq)
		}
		e.logOnCommit(ctx, line, append(attrs, "recorded", issue.LastDispatchSeq)...)
		return nil
	}
	if change == nil {
		e.warnOnCommit(ctx, unproven, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq,
			"reason", "a certified interval with no status change keeps only a record at phase done")
		return nil
	}
	if reading.Status != "todo" {
		// The source identifies the author of the status, not a movement proof for the reading.
		if echoUnderClose(issue, intake.DispatchIssue{Status: reading.Status, DaemonActor: change.DaemonActor}) {
			if kept, err := e.recordClosedSource(ctx, tx, *issue, source); err != nil || !kept {
				return err
			}
			e.logOnCommit(ctx, phaseEchoReadingKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq)
			return nil
		}
		e.logOnCommit(ctx, reopenedReadingLine, "issue", key, "status", reading.Status, "seq", reading.Seq, "source_seq", change.Seq)
		return nil
	}
	id, err := e.markedTodoWitness(ctx, tx, *issue, *change)
	if err != nil {
		return err
	}
	if id == nil {
		e.warnOnCommit(ctx, unprovenTodoLine, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq,
			"source_seq", change.Seq, "write", change.WriteID, "reason", "no kept identity of the issue's own next change proves the change")
		return nil
	}
	if kept, err := e.recordClosedSource(ctx, tx, *issue, source); err != nil || !kept {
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

// consumedSource says whether change, the newest status change at or below a reading of
// issue, is one the record has applied: its sequence is above zero and at or below the record's
// applied sequence, read in the transaction that decides (record.Issue.Outdates as of an event, the
// fence statusMoved spends a listing's proof by). The reading then shows the status the record took
// at that change, and every event after it up to the reading changed no status: a comment, a
// message or an edit. issue, still a member at phase done with the status done, keeps the decision
// its record already made. No identity is asked for here: the status repair retires a next change's
// identity once the record passed its write (record.Store.SweepStatusWrites), and the change it
// named is spent all the same.
func consumedSource(issue record.Issue, change intake.StatusChange) bool {
	return issue.Outdates(record.EventSeq, change.Seq) && issue.Phase == phase.Done && issue.Status == record.DoneStatus
}

// provenSource says whether source proves the newest status change at or below its reading at V:
// an actual status change S with 0 < S <= V, or, with no change, the reader's certification that
// the complete interval (LinksAfter, V] holds no status change (intake.ReadingSource.NoStatusChange).
// A nil Change without that certification proves nothing. keepClosedReading, validCloseSource and
// closeProjection.sourceLinks each refuse a source this refuses.
func provenSource(source intake.ReadingSource) bool {
	if change := source.Change; change != nil {
		return change.Changed && change.Seq > 0 && change.Seq <= source.Reading.Seq
	}
	return source.NoStatusChange
}

// consumedReading says whether source, a proven source of a reading of issue (provenSource), shows
// no status action the record has not taken, read in the transaction that decides: its change is
// consumed (consumedSource), or it certifies no status change in (LinksAfter, V] with LinksAfter at
// or below the record's applied sequence, while issue stands at phase done with the status done.
// Every event after the record's sequence up to the reading is then a comment, a message or an
// edit, so the record keeps the decision it already made. No endpoint, actor or empty read stands
// in for the certification.
func consumedReading(issue record.Issue, source intake.ReadingSource) bool {
	if source.Change != nil {
		return consumedSource(issue, *source.Change)
	}
	return source.NoStatusChange && source.LinksAfter <= issue.LastDispatchSeq && issue.Phase == phase.Done && issue.Status == record.DoneStatus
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
// record.ClosedMemberReading refuses. Adoption of a member whose status is not todo, and a person's or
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
