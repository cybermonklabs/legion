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

// keepClosedReading judges source against the record and mirror read in this transaction
// (judgeSource) and records the reading where the judgement keeps the record's close. The source
// is a controller turn's (keepClosedReadings), a close's own prepared one (consumeClose) or a held
// listing's (KeepListedClosedReadings), so its lines name no route. The record must still be a
// closed member behind the reading (record.ClosedMemberReading), with no gap in prepared link
// coverage. It proves the source in its own order (mirrorFirst): a mirror past the reading makes it
// stale, then a source that proves nothing (provenSource) is inconclusive, and neither records
// anything; a kept reading of another repository than the record's is refused where it would be
// recorded (recordClosedSource).
//
// Keeping the close records the original reading (recordOwnWrite): its title, rank, priority,
// parent, labels' hand-over, sequence and the status Dispatch shows, with committed status kept.
// For a listing, preparation also recovers the newest known links in the fetched events between
// its record's sequence and V. No such event means the links did not change and remain unknown on
// this reading. An unreadable links event makes the read inconclusive; a single-issue reading
// keeps its own links. recordOwnWrite takes known links before advancing the observation fence,
// so unseen link edits are not lost. The record then stands at V. Later passes read the child
// closed and need no source read for it, including after a marked event finds that fence
// (ownNextChangeWrite). A witnessed identity is matched here, at S, never V, and only once the
// reading is recorded. Nothing here moves a status, re-admits the issue, or grants
// person-confirmation authority.
func (e *Engine) keepClosedReading(ctx context.Context, tx pgx.Tx, key string, source intake.ReadingSource) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	reading, change := source.Reading, source.Change
	if !record.ClosedMemberReading(*issue, reading.Status, reading.Seq) {
		return nil
	}
	judged, err := e.judgeSource(ctx, tx, *issue, source, e.store.DispatchIssuesOf, mirrorFirst)
	if err != nil {
		return err
	}
	unproven := unprovenReadingLine
	if reading.Status == "todo" {
		unproven = unprovenTodoLine
	}
	switch judged.proof {
	case sourceOtherReading:
		return nil
	case sourceStale:
		e.warnOnCommit(ctx, staleReadingLine, "issue", key, "seq", reading.Seq, "mirror_seq", judged.mirror.Seq)
		return nil
	case sourceUnproven:
		e.warnOnCommit(ctx, unproven, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq, "reason", "no status change at or below the reading")
		return nil
	}
	if !judged.keep.keeps() {
		switch judged.keep {
		case sourceUncertified:
			e.warnOnCommit(ctx, unproven, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq,
				"reason", "a certified interval with no status change keeps only a record at phase done")
		case sourceReopen:
			e.logOnCommit(ctx, reopenedReadingLine, "issue", key, "status", reading.Status, "seq", reading.Seq, "source_seq", change.Seq)
		case sourceUnwitnessed:
			e.warnOnCommit(ctx, unprovenTodoLine, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq,
				"source_seq", change.Seq, "write", change.WriteID, "reason", "no kept identity of the issue's own next change proves the change")
		}
		return nil
	}
	if kept, err := e.recordClosedSource(ctx, tx, *issue, source); err != nil || !kept {
		return err
	}
	switch judged.keep {
	case sourceConsumed:
		line := consumedReadingKeptLine
		if reading.Status == "todo" {
			line = consumedTodoKeptLine
		}
		attrs := []any{"issue", key, "seq", reading.Seq}
		if change != nil {
			attrs = append(attrs, "source_seq", change.Seq)
		}
		e.logOnCommit(ctx, line, append(attrs, "recorded", issue.LastDispatchSeq)...)
	case sourcePhaseEcho:
		e.logOnCommit(ctx, phaseEchoReadingKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq)
	case sourceWitnessed:
		id := judged.witness
		if id.MatchedSeq == 0 {
			if err := e.store.MatchStatusWrite(ctx, tx, id.WriteID, change.Seq); err != nil {
				return err
			}
		}
		e.logOnCommit(ctx, staleTodoKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq, "write", id.WriteID,
			"recorded", issue.LastDispatchSeq)
	}
	return nil
}

// mirrorRead reads the mirror's rows of keys: the store's (record.Store.DispatchIssuesOf) for a
// judgement of the committed records, and the projection's (closeProjection.closeMirrors), which
// takes over them the observations its projected facts carry, for a judgement of projected ones.
type mirrorRead func(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error)

// sourceProof is what the proof of a reading's source against the record it reads finds
// (proveSource).
type sourceProof uint8

const (
	// sourceOtherReading is a source that is no newer reading of the record: it reads another key,
	// its link coverage starts past the record's sequence (intake.ReadingSource.LinksAfter), or the
	// record is not behind its reading.
	sourceOtherReading sourceProof = iota + 1
	// sourceForeign is a reading that resolves the issue to another repository than the record's.
	sourceForeign
	// sourceUnproven is a source that proves no newest status change at or below its reading
	// (provenSource).
	sourceUnproven
	// sourceStale is a reading the issue's own mirror row has already passed.
	sourceStale
	// sourceProven is a source that proves the newest status change at or below a newer reading of
	// the record, which the mirror has not passed.
	sourceProven
)

// sourceKeep is what the keep stage of a proven source of a closed member's reading finds
// (judgeSource): whether the record keeps its committed close over the reading, and why.
type sourceKeep uint8

const (
	// sourceConsumed is a reading whose newest status change the record has already taken
	// (consumedReading).
	sourceConsumed sourceKeep = iota + 1
	// sourceUncertified is a source that names no change and is not consumed: a certified interval
	// with no status change keeps only a record at phase done.
	sourceUncertified
	// sourcePhaseEcho is a newer non-todo status that is the daemon's own phase echo under the
	// close (echoUnderClose, with the change's author).
	sourcePhaseEcho
	// sourceReopen is any other newer non-todo status: a reopen that holds the parent.
	sourceReopen
	// sourceWitnessed is a newer todo that the exact identity of the issue's own next change's todo
	// write proves (markedTodoWitness).
	sourceWitnessed
	// sourceUnwitnessed is a newer todo that no such identity proves.
	sourceUnwitnessed
)

// keeps says whether the record keeps its committed close over the reading.
func (k sourceKeep) keeps() bool {
	return k == sourceConsumed || k == sourcePhaseEcho || k == sourceWitnessed
}

// sourceJudgment is judgeSource's answer: the proof, the issue's own mirror row where the proof
// read it, and, for a proven source, the keep stage's verdict with the witnessing identity of a
// witnessed todo.
type sourceJudgment struct {
	proof   sourceProof
	mirror  record.DispatchIssueRow
	keep    sourceKeep
	witness *record.StatusWriteID
}

// proofOrder is the order a judge of a close's source proves a source in (proveSource).
type proofOrder uint8

const (
	// proofFirst refuses a reading of another repository and an unproven source before it reads the
	// mirror, which it reads only for a source worth it: the order of the judges that select and
	// validate prepared sources (sourceLinks, validCloseSource).
	proofFirst proofOrder = iota
	// mirrorFirst reads the mirror before the proof, so a stale reading is stale whatever it proves,
	// and leaves the repository to the record of a kept reading (recordClosedSource), so only a kept
	// reading of another repository is refused as one: the order keepClosedReading names its
	// refusals in.
	mirrorFirst
)

// foreignReading says whether reading, a reading of issue, resolves the issue to another
// repository than the record's, compared under configured renames (sameRepository): the one rule
// by which a source's proof refuses a reading as foreign (proveSource, sourceForeign) and a kept
// reading is refused where it would be recorded (recordClosedSource). A reading that resolves no
// repository is no foreign one.
func (e *Engine) foreignReading(issue record.Issue, reading intake.DispatchIssue) bool {
	return reading.ResolvedRepo != "" && !e.sameRepository(issue.Repo, reading.ResolvedRepo)
}

// proveSource proves source, the source of a reading of issue at V, against issue as the caller
// read it: a source of no newer reading of issue proves nothing of it (sourceOtherReading); in
// order's order, a reading of another repository is foreign and a source that proves no newest
// status change is unproven; and the issue's own mirror row (mirrors) past V makes the reading
// stale. It asks nothing of the member's close: a still-verifying member that another's source
// induces to close, and a source its reading will judge a reopen, are proven alike, so a prepared
// source keeps its proof until its close (validCloseSource). It writes and logs nothing, and reads
// only the mirror.
func (e *Engine) proveSource(ctx context.Context, tx pgx.Tx, issue record.Issue, source intake.ReadingSource, mirrors mirrorRead,
	order proofOrder) (sourceProof, record.DispatchIssueRow, error) {
	reading := source.Reading
	if reading.Key != issue.Key || source.LinksAfter > issue.LastDispatchSeq || !issue.Behind(reading.Seq) {
		return sourceOtherReading, record.DispatchIssueRow{}, nil
	}
	unproven := !provenSource(source)
	if order == proofFirst {
		switch {
		case e.foreignReading(issue, reading):
			return sourceForeign, record.DispatchIssueRow{}, nil
		case unproven:
			return sourceUnproven, record.DispatchIssueRow{}, nil
		}
	}
	rows, err := mirrors(ctx, tx, []string{issue.Key})
	if err != nil {
		return 0, record.DispatchIssueRow{}, err
	}
	mirror := ownMirror(rows, issue.Key)
	switch {
	case mirror.Seq > reading.Seq:
		return sourceStale, mirror, nil
	case unproven:
		return sourceUnproven, mirror, nil
	}
	return sourceProven, mirror, nil
}

// judgeSource proves source against issue (proveSource) and, for a proven source, judges whether
// issue, a closed member, keeps its close over the reading, in this order: a consumed reading
// keeps it (consumedReading), a source with no change and no consumed interval keeps nothing, a
// newer non-todo status keeps it only as the daemon's own phase echo (echoUnderClose: the source
// names the status's author, not a movement proof), and a newer todo only with the exact
// next-change witness (markedTodoWitness), whose identity it answers and does not match: the
// caller that records the reading matches it. The caller reads issue (the transaction's record, or
// the projection's), passes the mirror its judgement reads, and the order of its proof. It writes
// and logs nothing, and reads only the mirror and a todo's identity.
func (e *Engine) judgeSource(ctx context.Context, tx pgx.Tx, issue record.Issue, source intake.ReadingSource, mirrors mirrorRead,
	order proofOrder) (sourceJudgment, error) {
	proof, mirror, err := e.proveSource(ctx, tx, issue, source, mirrors, order)
	judged := sourceJudgment{proof: proof, mirror: mirror}
	if err != nil || proof != sourceProven {
		return judged, err
	}
	reading, change := source.Reading, source.Change
	switch {
	case consumedReading(issue, source):
		judged.keep = sourceConsumed
	case change == nil:
		judged.keep = sourceUncertified
	case reading.Status != "todo":
		judged.keep = sourceReopen
		if echoUnderClose(&issue, intake.DispatchIssue{Status: reading.Status, DaemonActor: change.DaemonActor}) {
			judged.keep = sourcePhaseEcho
		}
	default:
		if judged.witness, err = e.markedTodoWitness(ctx, tx, issue, *change); err != nil {
			return sourceJudgment{}, err
		}
		judged.keep = sourceUnwitnessed
		if judged.witness != nil {
			judged.keep = sourceWitnessed
		}
	}
	return judged, nil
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
// A nil Change without that certification proves nothing. proveSource, the one proof every judge
// of a close's source reads, refuses a source this refuses.
func provenSource(source intake.ReadingSource) bool {
	if change := source.Change; change != nil {
		return change.Changed && change.Seq > 0 && change.Seq <= source.Reading.Seq
	}
	return source.NoStatusChange
}

// consumedReading says whether source, a proven source of a reading of issue (provenSource), shows
// no status action the record has not taken, read in the transaction that decides: its change is
// consumed (consumedSource), or it certifies no status change in (LinksAfter, V], with LinksAfter
// at or below the record's applied sequence, as proveSource has already required of every proven
// source, while issue stands at phase done with the status done. Every event after the record's
// sequence up to the reading is then a comment, a message or an edit, so the record keeps the
// decision it already made. No endpoint, actor or empty read stands in for the certification.
func consumedReading(issue record.Issue, source intake.ReadingSource) bool {
	if source.Change != nil {
		return consumedSource(issue, *source.Change)
	}
	return source.NoStatusChange && issue.Phase == phase.Done && issue.Status == record.DoneStatus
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
// generation replaced it through a write that clears the field and the status (writeEntered, by
// ReenterChild or, through enterChild, by adoption's todo), so the done is that later generation's.
// Re-admission clears the field too, but it makes the issue the root of a tree of its own with
// HandedOverFrom set, which record.ClosedMemberReading refuses. Adoption of a member whose status
// is not todo, and a person's or the owning architect's done during an open change, leave the
// field set, and that reading holds.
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
