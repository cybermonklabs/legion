package admit

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// passRead is one read of what an admission pass judges (passReadOf): the project's live records,
// every project's slots and the line facts over those records, beside the transaction it was taken
// in and how many rows that transaction had written to the tables a judgement reads when the read
// was taken (record.Store.JudgedWrites), with counted false where Postgres kept no such count. The
// count is taken before the read, so a write anywhere in the transaction after it, by any code,
// makes a later count differ; and a count is the transaction's own, so a read of another
// transaction never stands in this one. named is the moment of the transaction's writes of issues'
// records the read was taken at (record.IssueRecordsMark): the writes after it that named their
// issues are the ones a read of those issues by key accounts for (refreshWritten).
type passRead struct {
	tx      pgx.Tx
	writes  int64
	counted bool
	named   record.IssueRecordMark
	issues  []record.Issue
	slots   []record.Slot
	facts   record.LineFacts
}

// passJudgement is a pass's read (passRead) and, when judged is set, the judgement of the line the
// pass made over it (blockers.JudgeLine): its mirror rows, its facts as the judgement filled them,
// its line and the rows the line left behind. The read's slots are every project's; the line was
// judged over the project's own among them (record.OwnSlots).
type passJudgement struct {
	passRead
	judged      bool
	rows        map[string]blockers.Row
	judgedFacts record.LineFacts
	line        []record.LineEntry
	dropped     []record.HeldIssue
}

// readPass reuses the pass's last read while it stands in tx (stands), and otherwise reads the
// project afresh with the transaction's count first (readLive), so a later write invalidates the
// read. A rank-only write may retain the read without retaining its judgement (putRankState).
func (a *operation) readPass(ctx context.Context, tx pgx.Tx) (passRead, error) {
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if a.stands(tx, writes, counted) {
		return a.last.passRead, nil
	}
	return a.readLive(ctx, tx, writes, counted)
}

// readLive reads the project's live records (liveIssues, which counts the read among the fact's)
// and builds the pass read over them (passReadOf) at writes and counted, the transaction's count
// its caller took before this read.
func (a *Admission) readLive(ctx context.Context, tx pgx.Tx, writes int64, counted bool) (passRead, error) {
	issues, err := a.liveIssues(ctx, tx)
	if err != nil {
		return passRead{}, fmt.Errorf("list admission issues: %w", err)
	}
	return a.passReadOf(ctx, tx, writes, counted, issues)
}

// passReadOf is the pass read of issues in tx: every project's slots and the line facts over
// issues (lineFacts), both read now, at writes and counted, the transaction's count taken before
// issues were read (record.Store.JudgedWrites), and at the transaction's writes of issues' records
// as they stand (record.IssueRecordsMark), which no write between that count and this read moves.
// Every pass read is built here, the project's full read (readLive) and the read by key of the
// issues a pass's writes named (refreshIssues) alike, so an input the read adds is read in one
// place.
func (a *Admission) passReadOf(ctx context.Context, tx pgx.Tx, writes int64, counted bool, issues []record.Issue) (passRead, error) {
	named := record.IssueRecordsMark(ctx)
	slots, err := a.store.Slots(ctx, tx)
	if err != nil {
		return passRead{}, fmt.Errorf("list admission slots: %w", err)
	}
	facts, err := a.lineFacts(ctx, tx, issues)
	if err != nil {
		return passRead{}, err
	}
	return passRead{tx: tx, writes: writes, counted: counted, named: named, issues: issues, slots: slots, facts: facts}, nil
}

// judged records, as this pass's last judgement, the judgement of the line JudgeLine answered over
// read (rows, facts, line and dropped), and answers it.
func (a *operation) judged(read passRead, rows map[string]blockers.Row, facts record.LineFacts, line []record.LineEntry, dropped []record.HeldIssue) *passJudgement {
	a.last = &passJudgement{passRead: read, judged: true, rows: rows, judgedFacts: facts, line: line, dropped: dropped}
	return a.last
}

// judge judges the line over read (blockers.JudgeLine, under this pass's clock) and records the
// judgement as this pass's last (judged).
func (a *operation) judge(ctx context.Context, tx pgx.Tx, read passRead) (*passJudgement, error) {
	rows, facts, line, dropped, err := blockers.JudgeLine(ctx, tx, a.store, a.project, read.issues, record.OwnSlots(read.issues, read.slots), read.facts, nil, a.now())
	if err != nil {
		return nil, err
	}
	return a.judged(read, rows, facts, line, dropped), nil
}

// finalJudgement is the judgement of the project's admission over the transaction's records as
// they stand now, after every write the transaction has made so far, the workflow handler's ahead
// of this pass and the pass's own promotions and releases among them. It is the pass's last
// judgement (last) where the transaction has written no row a judgement reads since the read that
// judgement was made over (standingLast). Then a fresh read would read the same rows and a fresh
// judgement judge them alike, so the pass judges nothing again. Where the pass's last read stands
// and it made no judgement over it (the entry sweep's, or one a rank write kept: putRankState), it
// judges that read and reads the project's records no second time, though the judgement still
// reads the Dispatch mirror's facts and the rank (blockers.JudgeLine). Otherwise, and wherever
// Postgres keeps no counts, it reads the project again and judges that read. Either way the
// answer is recorded as the pass's last judgement, so a second caller at the pass's end gets the
// same judgement.
//
// The rows a pass writes after this — the block's own row and its state event, a controller
// notice — are no input of any judgement: the block's table is not among the tables a judgement
// reads, and the only outbox rows a judgement reads are the starts the project owes
// (record.Store.OwedStarts), which no such write is. That is why the pass's end judges once and
// hands the one judgement to each of its readers (endPass) rather than asking this again after
// each write.
func (a *operation) finalJudgement(ctx context.Context, tx pgx.Tx) (*passJudgement, error) {
	return a.finalJudgementSince(ctx, tx, nil)
}

// finalJudgementSince is finalJudgement where writes the pass did not make followed its last
// read, and before is that read as it stood just before them (standingLast): the writes of a
// fact's settlement after the fact's pass (SettleFact). Where the pass's last read no longer
// stands, it judges before with the issues those writes named read again by key
// (refreshWritten) rather than a read of the project. A nil before is finalJudgement's.
func (a *operation) finalJudgementSince(ctx context.Context, tx pgx.Tx, before *passRead) (*passJudgement, error) {
	read, err := a.standingLast(ctx, tx)
	if err != nil {
		return nil, err
	}
	if read != nil && a.last.judged {
		return a.last, nil
	}
	if read == nil {
		fresh, err := a.refreshWritten(ctx, tx, before, nil)
		if err != nil {
			return nil, err
		}
		read = &fresh
	}
	return a.judge(ctx, tx, *read)
}

// stands says whether the pass's last read (last) stands in tx at writes and counted, the
// transaction's count now (record.Store.JudgedWrites): it was taken in tx, and both counts are ok
// and equal, so tx has written no row a judgement reads since. It is the one test of a standing
// read, which readPass and standingLast both ask.
func (a *operation) stands(tx pgx.Tx, writes int64, counted bool) bool {
	last := a.last
	return last != nil && last.tx == tx && last.counted && counted && last.writes == writes
}

// standingLast is the pass's last read where it still stands in tx (stands), and nil where it no
// longer does or the pass has read nothing: the read that a refresh after later writes is built
// from (refreshWritten), taken before those writes.
func (a *operation) standingLast(ctx context.Context, tx pgx.Tx) (*passRead, error) {
	if a.last == nil {
		return nil, nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil || !a.stands(tx, writes, counted) {
		return nil, err
	}
	read := a.last.passRead
	return &read, nil
}

// keepLastAcross runs write and keeps the pass's last read (last) across it: where that read
// stood in tx immediately before the write (standingLast), it is moved to the transaction's count
// after the write, and keepLastAcross answers true. A write may run through it only where it
// writes no input of the pass's read, so the kept read still describes the transaction. Two kinds
// do: output alone (the admission block, a controller notice), which is no input of the read's
// judgement either, so the judgement is kept with the read; and the rank alone (putRankState),
// which the judgement reads but the read does not, so its caller drops the judgement and keeps the
// read. A start, and any other write of a judgement's input, never runs through it.
func (a *operation) keepLastAcross(ctx context.Context, tx pgx.Tx, write func() error) (bool, error) {
	stood, err := a.standingLast(ctx, tx)
	if err != nil {
		return false, err
	}
	if err := write(); err != nil {
		return false, err
	}
	if stood == nil {
		return false, nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return false, err
	}
	a.last.writes, a.last.counted = writes, counted
	return true, nil
}

// refreshWritten is the read after writes made since before, the pass's last read where it stood
// just before them (standingLast), so every earlier write of the transaction is already in before.
// Where every write since before to an issue's record named its issue
// (record.IssueRecordsSince), before with the issues of keys and of those writes read again by key
// (refreshIssues) is what a full read of the project would answer, since the slots and the line
// facts are read afresh beside them. That holds for every promotion a round makes, a first phase's
// start and the members a re-admitted tree's promotion brings back among them, for the rows
// restoreContinuations gives back, and for the writes of a fact's settlement after the fact's pass
// (SettleFact). keys are the issues the caller's writes were about: a round's promotions, or the
// restored rows' issues, a slice the caller reads no more, which the issues the writes named are
// appended to. Where before is nil, a read that no longer stood before the writes, or where that
// read by key cannot stand, it is the project's full read (readPass).
func (a *operation) refreshWritten(ctx context.Context, tx pgx.Tx, before *passRead, keys []string) (passRead, error) {
	if before == nil {
		return a.readPass(ctx, tx)
	}
	fmt.Println("DEBUGR2 refreshWritten keys", keys)
	named, ok := record.IssueRecordsSince(ctx, before.named)
	if !ok {
		return a.readPass(ctx, tx)
	}
	fmt.Println("DEBUGR2 named", named)
	for _, key := range named {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if refreshed, ok, err := a.refreshIssues(ctx, tx, *before, keys); err != nil || ok {
		return refreshed, err
	}
	return a.readPass(ctx, tx)
}

// refreshIssues is read with the issues of keys read again by key (record.Store.IssuesOf) into a
// copy of read's issues, and the pass read built over that copy (passReadOf), so slots and line
// facts are always read afresh. The transaction's count is taken before IssuesOf, as readPass
// takes it before its read. It answers false, and its caller reads the project in full, where the
// refresh cannot stand for that read: the transaction keeps no count, a key names no issue of
// read, IssuesOf answers more or fewer rows than keys, or a refreshed issue is unknown to read or
// done.
func (a *Admission) refreshIssues(ctx context.Context, tx pgx.Tx, read passRead, keys []string) (passRead, bool, error) {
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil || !counted {
		return passRead{}, false, err
	}
	positions := make(map[string]int, len(read.issues))
	for i := range read.issues {
		positions[read.issues[i].Key] = i
	}
	fmt.Println("DEBUGR2 refreshIssues keys", keys, "known", len(read.issues))
	for _, key := range keys {
		if _, known := positions[key]; !known {
			return passRead{}, false, nil
		}
	}
	refreshed, err := a.store.IssuesOf(ctx, tx, a.project, keys)
	if err != nil {
		return passRead{}, false, fmt.Errorf("refresh admission issues %v by key: %w", keys, err)
	}
	if len(refreshed) != len(keys) {
		return passRead{}, false, nil
	}
	for _, issue := range refreshed {
		if _, known := positions[issue.Key]; !known || issue.Phase == phase.Done {
			return passRead{}, false, nil
		}
	}
	// The previous judgement may still refer to its read; do not change that snapshot in place.
	issues := slices.Clone(read.issues)
	for _, issue := range refreshed {
		issues[positions[issue.Key]] = issue
	}
	fresh, err := a.passReadOf(ctx, tx, writes, counted, issues)
	if err != nil {
		return passRead{}, false, err
	}
	return fresh, true, nil
}

// admission is the admission judgement of j under cap (blockers.AdmissionOf): the block and its
// parts, read from j alone.
func (j *passJudgement) admission(cap int) blockers.AdmissionJudgement {
	return blockers.AdmissionOf(j.issues, record.OwnSlots(j.issues, j.slots), j.rows, j.judgedFacts, j.line, j.dropped, cap)
}

// slotWaiters is the issues of j's line that wait for a slot alone (blockers.SlotWaiters), over
// the `admission.blocked` of j.
func (j *passJudgement) slotWaiters() []string {
	return blockers.SlotWaiters(j.line, blockers.Blocked(j.rows, j.issues, j.line, j.judgedFacts))
}
