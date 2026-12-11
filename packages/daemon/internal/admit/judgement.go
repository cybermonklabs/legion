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

// passRead is one read of what an admission pass judges (reread): the project's live records,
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
// Otherwise it takes reread with the count first, so a later write invalidates the snapshot.
// A rank-only write may retain the read without retaining its judgement (putRankState).
func (a *Admission) readPass(ctx context.Context, tx pgx.Tx) (passRead, error) {
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if last := a.last; last != nil && last.tx == tx && last.counted && counted && last.writes == writes {
		return last.passRead, nil
	}
	issues, slots, facts, err := a.reread(ctx, tx)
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

// rebaseOutput keeps a standing judgement across a write of output alone. Its caller checks
// lastStands immediately before that write; starts and other judgement inputs must never use it.
// Only serialized admission passes call this, not TellController's independent transaction.
func (a *Admission) rebaseOutput(ctx context.Context, tx pgx.Tx, stood bool) error {
	if !stood {
		return nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return err
	}
	a.last.writes, a.last.counted = writes, counted
	return nil
}

// promotionRefreshSafe limits keyed refreshes to promotions whose issue-column writes are
// confined to the candidate and IssuesWritten. First-phase starts and member returns can also
// change plan-derived records outside that set, so they still need the full project read.
func promotionRefreshSafe(treeSizes map[string]int, candidate record.LineEntry) bool {
	switch candidate.Kind {
	case record.LineReturning, record.LineWaitingOnIssue:
		return true
	case record.LineAnswered, record.LineQueuedRoot:
		// An answered root is always written back at admitted before its architect resumes;
		// a queued root instead retains the phase it brought into this promotion.
		if candidate.Kind == record.LineQueuedRoot && candidate.Issue.Phase != phase.Admitted {
			return false
		}
		return treeSizes[candidate.Issue.Tree] == 1
	default:
		return false
	}
}

// refreshPromoted refreshes a round's proven write set, never an arbitrary stale snapshot.
// trusted means the counted read still stood immediately before the round and every promotion
// passed promotionRefreshSafe. Slots and line facts are always read afresh; IssuesOf also reads
// permit, handout, hold and running-plan columns that IssuesWritten alone cannot account for.
func (a *Admission) refreshPromoted(ctx context.Context, tx pgx.Tx, read passRead, keys []string, trusted bool) (passRead, error) {
	if !trusted || !read.counted || read.tx != tx {
		return a.readPass(ctx, tx)
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if !counted {
		return a.readPass(ctx, tx)
	}
	positions := make(map[string]int, len(read.issues))
	for i := range read.issues {
		positions[read.issues[i].Key] = i
	}
	for _, key := range record.IssuesWritten(ctx) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	for _, key := range keys {
		if _, known := positions[key]; !known {
			return a.readPass(ctx, tx)
		}
	}
	refreshed, err := a.store.IssuesOf(ctx, tx, a.project, keys)
	if err != nil {
		return passRead{}, fmt.Errorf("refresh promoted admission issues: %w", err)
	}
	if len(refreshed) != len(keys) {
		return a.readPass(ctx, tx)
	}
	for _, issue := range refreshed {
		if _, known := positions[issue.Key]; !known || issue.Phase == phase.Done {
			return a.readPass(ctx, tx)
		}
	}
	// The previous judgement may still refer to its read; do not change that snapshot in place.
	issues := slices.Clone(read.issues)
	for _, issue := range refreshed {
		issues[positions[issue.Key]] = issue
	}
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
