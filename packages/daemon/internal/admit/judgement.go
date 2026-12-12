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
// transaction never stands in this one.
type passRead struct {
	tx      pgx.Tx
	writes  int64
	counted bool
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

// readPass reuses the last read only while its transaction and write count still stand.
// Otherwise it reads the project afresh with the count first (readLive), so a later write
// invalidates the snapshot.
// A rank-only write may retain the read without retaining its judgement (putRankState).
func (a *Admission) readPass(ctx context.Context, tx pgx.Tx) (passRead, error) {
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if last := a.last; last != nil && last.tx == tx && last.counted && counted && last.writes == writes {
		return last.passRead, nil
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
// issues were read (record.Store.JudgedWrites). Every pass read is built here, the project's full
// read (readLive) and the keyed refresh of a round's promotions (refreshKeyed) alike, so an input
// the read adds is read in one place.
func (a *Admission) passReadOf(ctx context.Context, tx pgx.Tx, writes int64, counted bool, issues []record.Issue) (passRead, error) {
	slots, err := a.store.Slots(ctx, tx)
	if err != nil {
		return passRead{}, fmt.Errorf("list admission slots: %w", err)
	}
	facts, err := a.lineFacts(ctx, tx, issues)
	if err != nil {
		return passRead{}, err
	}
	return passRead{tx: tx, writes: writes, counted: counted, issues: issues, slots: slots, facts: facts}, nil
}

// judged records, as this pass's last judgement, the judgement of the line JudgeLine answered over
// read (rows, facts, line and dropped), and answers it.
func (a *Admission) judged(read passRead, rows map[string]blockers.Row, facts record.LineFacts, line []record.LineEntry, dropped []record.HeldIssue) *passJudgement {
	a.last = &passJudgement{passRead: read, judged: true, rows: rows, judgedFacts: facts, line: line, dropped: dropped}
	return a.last
}

// judge judges the line over read (blockers.JudgeLine, under this pass's clock) and records the
// judgement as this pass's last (judged).
func (a *Admission) judge(ctx context.Context, tx pgx.Tx, read passRead) (*passJudgement, error) {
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
// judgement was made over (lastStands). Then a fresh read would read the same rows and a fresh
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
func (a *Admission) finalJudgement(ctx context.Context, tx pgx.Tx) (*passJudgement, error) {
	stands, err := a.lastStands(ctx, tx)
	if err != nil {
		return nil, err
	}
	if stands {
		if a.last.judged {
			return a.last, nil
		}
		return a.judge(ctx, tx, a.last.passRead)
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return nil, err
	}
	return a.judge(ctx, tx, read)
}

// lastStands says whether the pass's last read (last) still stands in tx: it was taken in tx,
// and tx has written no row a judgement reads since, so both counts are ok and equal
// (record.Store.JudgedWrites answers the count that read was taken at).
func (a *Admission) lastStands(ctx context.Context, tx pgx.Tx) (bool, error) {
	last := a.last
	if last == nil || last.tx != tx || !last.counted {
		return false, nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	return err == nil && counted && writes == last.writes, err
}

// standingRead is the pass's last read where it still stands in tx (lastStands), and a fresh read
// of the project (readPass) otherwise: a pass that follows a judgement of the same records in its
// own transaction, with nothing a judgement reads written between — a rank read's pass after the
// check of its answer (applyRankRead) — reads them no second time.
func (a *Admission) standingRead(ctx context.Context, tx pgx.Tx) (passRead, error) {
	stands, err := a.lastStands(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if stands {
		return a.last.passRead, nil
	}
	return a.readPass(ctx, tx)
}

// keepLastAcross runs write and keeps the pass's last read (last) across it: where that read
// stood in tx immediately before the write (lastStands), it is moved to the transaction's count
// after the write, and keepLastAcross answers true. A write may run through it only where it
// writes no input of the pass's read, so the kept read still describes the transaction. Two kinds
// do: output alone (the admission block, a controller notice), which is no input of the read's
// judgement either, so the judgement is kept with the read; and the rank alone (putRankState),
// which the judgement reads but the read does not, so its caller drops the judgement and keeps the
// read. A start, and any other write of a judgement's input, never runs through it. Only
// serialized admission passes call it, never TellController's independent transaction, which
// must not read or change last.
func (a *Admission) keepLastAcross(ctx context.Context, tx pgx.Tx, write func() error) (bool, error) {
	stood, err := a.lastStands(ctx, tx)
	if err != nil {
		return false, err
	}
	if err := write(); err != nil {
		return false, err
	}
	if !stood {
		return false, nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return false, err
	}
	a.last.writes, a.last.counted = writes, counted
	return true, nil
}

// promotionsRefreshSafe says whether the promotions of a round over issues confine their
// issue-column writes to the promoted issues and IssuesWritten, so the keyed refresh
// (refreshKeyed) reads everything they wrote. A return (LineReturning) and an ended wait
// (LineWaitingOnIssue) do. An answered root, and a queued root at admitted, do where no other issue
// of issues is in the root's tree. First-phase starts and member returns can also change
// plan-derived records outside that set, so they still need the full project read. The trees'
// members are counted once, and only where a root needs them.
func promotionsRefreshSafe(issues []record.Issue, promoted []record.LineEntry) bool {
	var members map[string]int
	for _, entry := range promoted {
		switch entry.Kind {
		case record.LineReturning, record.LineWaitingOnIssue:
		case record.LineAnswered, record.LineQueuedRoot:
			// An answered root is always written back at admitted before its architect resumes;
			// a queued root instead retains the phase it brought into this promotion.
			if entry.Kind == record.LineQueuedRoot && entry.Issue.Phase != phase.Admitted {
				return false
			}
			if members == nil {
				members = make(map[string]int)
				for i := range issues {
					members[issues[i].Tree]++
				}
			}
			if members[entry.Issue.Tree] != 1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// refreshPromoted refreshes a round's proven write set, never an arbitrary stale snapshot.
// trusted means the counted read still stood immediately before the round and the round's
// promotions passed promotionsRefreshSafe; then the answer is the keyed refresh of read
// (refreshKeyed). Where trusted is false, or the keyed refresh cannot be trusted, it is the
// project's full read (readPass).
func (a *Admission) refreshPromoted(ctx context.Context, tx pgx.Tx, read passRead, keys []string, trusted bool) (passRead, error) {
	if trusted {
		refreshed, ok, err := a.refreshKeyed(ctx, tx, read, keys)
		if err != nil || ok {
			return refreshed, err
		}
	}
	return a.readPass(ctx, tx)
}

// refreshRestored is the read after restoreContinuations gave the rows of restored back. The
// restore writes those rows and its issues' release marks and nothing else (grantSlot), so where
// read stood immediately before it (stood, lastStands), every other write of the transaction is
// already in read, and read with the issues of restored read again by key (refreshIssues) is what
// a full read would answer. Otherwise, or where that refresh cannot stand, it is the project's
// full read (readPass).
func (a *Admission) refreshRestored(ctx context.Context, tx pgx.Tx, read passRead, restored []string, stood bool) (passRead, error) {
	if stood {
		refreshed, ok, err := a.refreshIssues(ctx, tx, read, restored)
		if err != nil || ok {
			return refreshed, err
		}
	}
	return a.readPass(ctx, tx)
}

// refreshKeyed is the keyed refresh of read after a round's promotions: the issues of keys and of
// IssuesWritten read again by key (refreshIssues). IssuesOf also reads permit, handout, hold and
// running-plan columns that IssuesWritten alone cannot account for.
func (a *Admission) refreshKeyed(ctx context.Context, tx pgx.Tx, read passRead, keys []string) (passRead, bool, error) {
	for _, key := range record.IssuesWritten(ctx) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return a.refreshIssues(ctx, tx, read, keys)
}

// refreshIssues is read with the issues of keys read again by key (record.Store.IssuesOf) into a
// copy of read's issues, and the pass read built over that copy (passReadOf), so slots and line
// facts are always read afresh. The transaction's count is taken before IssuesOf, as readPass
// takes it before its read. It answers false, and its caller reads the project in full, where the
// refresh cannot stand for that read: read is uncounted or another transaction's, the transaction
// keeps no count, a key names no issue of read, IssuesOf answers more or fewer rows than keys, or
// a refreshed issue is unknown to read or done.
func (a *Admission) refreshIssues(ctx context.Context, tx pgx.Tx, read passRead, keys []string) (passRead, bool, error) {
	if !read.counted || read.tx != tx {
		return passRead{}, false, nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil || !counted {
		return passRead{}, false, err
	}
	positions := make(map[string]int, len(read.issues))
	for i := range read.issues {
		positions[read.issues[i].Key] = i
	}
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
