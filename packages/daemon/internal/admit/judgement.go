package admit

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// passRead is one read of what an admission pass judges (reread): the project's live records,
// every project's slots and the line facts over those records, beside the transaction it was taken
// in and how many rows that transaction had written to the tables a judgement reads when the read
// was taken (record.Store.JudgedWrites), with counted false where Postgres kept no such count. The
// count is taken before the read, so a write anywhere in the transaction after it, by any code,
// makes a later count differ; and a count is the transaction's own, so a read of another
// transaction never stands in this one. viewed is the earlier read this read is, where the pass
// took that read (Admission.viewed) for its own (readPass), whose mirror rows a judgement of it
// starts from (judgeLine), and nil for a read the pass took itself.
type passRead struct {
	tx      pgx.Tx
	writes  int64
	counted bool
	issues  []record.Issue
	slots   []record.Slot
	facts   record.LineFacts
	viewed  *passJudgement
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

// readPass is reread with the transaction's count of the rows a judgement reads taken first
// (record.Store.JudgedWrites), and it is what every pass reads its records through, so the pass's
// end can tell whether that read still stands (finalJudgement). Where a read taken before the pass
// (Admission.viewed) was taken in tx and the count has not moved since, that read is this one, by
// the rule finalJudgement keeps (viewRead). Nothing sets Admission.viewed, so every pass reads the
// project itself. Each call takes the earlier read once, whatever it answers.
func (a *Admission) readPass(ctx context.Context, tx pgx.Tx) (passRead, error) {
	viewed := a.viewed
	a.viewed = nil
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if viewed != nil && viewed.tx == tx && viewed.counted && counted && writes == viewed.writes {
		return a.viewRead(ctx, tx, viewed)
	}
	issues, slots, facts, err := a.reread(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	return passRead{tx: tx, writes: writes, counted: counted, issues: issues, slots: slots, facts: facts}, nil
}

// viewRead is the read readPass takes where the earlier read (viewed) still stands by the count of
// the rows written: the same records, slots and facts, asked again for nothing but the one input
// of a read that moves with the clock and not with a write, the starts the project owes, which
// leave out a start whose lease has not lapsed at the store's clock (record.Store.OwedStarts).
// That read is the one statement of reread that takes the clock, and nothing before it in reread
// takes it, so asking it first, where reread would ask it, keeps the clock's calls as they were.
// Where it answers the starts the earlier read read, no lease lapsed between the two moments and
// that read is this one. Where a lease lapsed, the facts are read again over the earlier read's
// records and slots, which no write has moved, with the starts this read answered (owedRead), so
// the clock is not taken twice.
func (a *Admission) viewRead(ctx context.Context, tx pgx.Tx, viewed *passJudgement) (passRead, error) {
	owed, err := a.store.OwedStarts(ctx, tx, a.project)
	if err != nil {
		return passRead{}, err
	}
	read := viewed.passRead
	if slices.EqualFunc(owed, read.facts.OwedRows, sameOwedStart) {
		read.viewed = viewed
		return read, nil
	}
	if read.facts, err = a.lineFacts(ctx, tx, owedRead{Store: a.store, owed: owed}, read.issues); err != nil {
		return passRead{}, err
	}
	return read, nil
}

// sameOwedStart says whether two reads of an owed start answered the same row alike: every field
// equal, the creation time as the same instant.
func sameOwedStart(now, then record.OwedStart) bool {
	if !now.CreatedAt.Equal(then.CreatedAt) {
		return false
	}
	now.CreatedAt = then.CreatedAt
	return now == then
}

// owedRead is a store whose OwedStarts answers owed, the starts a read has already asked for at its
// clock (viewRead), so a read of the facts through it asks for them, and takes the clock, no second
// time. Every other read is the store's it holds.
type owedRead struct {
	record.Store
	owed []record.OwedStart
}

func (s owedRead) OwedStarts(context.Context, pgx.Tx, string) ([]record.OwedStart, error) {
	return s.owed, nil
}

// judged records, as this pass's last judgement, the judgement of the line JudgeLine answered over
// read (rows, facts, line and dropped), and answers it.
func (a *Admission) judged(read passRead, rows map[string]blockers.Row, facts record.LineFacts, line []record.LineEntry, dropped []record.HeldIssue) *passJudgement {
	a.last = &passJudgement{passRead: read, judged: true, rows: rows, judgedFacts: facts, line: line, dropped: dropped}
	return a.last
}

// judge judges the line over read (judgeLine, under this pass's clock) and records the judgement
// as this pass's last (judged).
func (a *Admission) judge(ctx context.Context, tx pgx.Tx, read passRead) (*passJudgement, error) {
	rows, facts, line, dropped, err := a.judgeLine(ctx, tx, read, read.slots, a.now())
	if err != nil {
		return nil, err
	}
	return a.judged(read, rows, facts, line, dropped), nil
}

// judgeLine is blockers.JudgeLine over read's records and facts with slots, at now: the first
// judgement of a read (judge, promoteHolds). Where read is an earlier read (readPass) and slots
// are its own very slice, the judgement starts from the mirror rows that read's judgement read
// (viewed.rows): the count of the rows written has not moved since, so neither has the mirror, and
// a judgement of the same records, slots and facts asks for the rows of the same issues before it
// builds its line, so it reads none of them again. It is still made at now and not at the earlier
// read's moment, so what a judgement reads against its clock reads the pass's own moment: the end
// of a root's linger, which gives a member the tree_closed word (record.HeldReasonOf), and the end
// of a holder's grace (record.LineFacts.InWaitGrace), which moves the line. After the line it asks
// for the rows of the issues the line names (blockers.Judged over record.WaitingIssues): where
// those are the issues the earlier line named, the rows it answers are that judgement's, as a
// judgement from no rows would answer them; where they are not, as a grace that ran out between
// the two moments can make them, the earlier rows are not the ones this judgement would have
// read, and it judges again from none at the same moment.
func (a *Admission) judgeLine(ctx context.Context, tx pgx.Tx, read passRead, slots []record.Slot, now time.Time) (map[string]blockers.Row, record.LineFacts, []record.LineEntry, []record.HeldIssue, error) {
	own := record.OwnSlots(read.issues, slots)
	if viewed := read.viewed; viewed != nil && len(slots) == len(read.slots) && (len(slots) == 0 || &slots[0] == &read.slots[0]) {
		rows, facts, line, dropped, err := blockers.JudgeLine(ctx, tx, a.store, a.project, read.issues, own, read.facts, maps.Clone(viewed.rows), now)
		if err != nil || sameKeys(blockers.Judged(read.issues, record.WaitingIssues(line)), blockers.Judged(read.issues, record.WaitingIssues(viewed.line))) {
			return rows, facts, line, dropped, err
		}
	}
	return blockers.JudgeLine(ctx, tx, a.store, a.project, read.issues, own, read.facts, nil, now)
}

// sameKeys says whether two lists of keys name the same keys, each read as a set.
func sameKeys(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

// finalJudgement is the judgement of the project's admission over the transaction's records as
// they stand now, after every write the transaction has made so far, the workflow handler's ahead
// of this pass and the pass's own promotions and releases among them. It is the pass's last
// judgement (last) where the transaction has written no row a judgement reads since the read that
// judgement was made over: both counts are ok and equal (record.Store.JudgedWrites answers the
// count that read was taken at). Then a fresh read would read the same rows and a fresh judgement
// judge them alike, so the pass judges nothing again. Where the pass's last read stands and it
// made no judgement over it (the entry sweep's), it judges that read and reads the project's
// records no second time, though the judgement still reads the Dispatch mirror's facts
// (blockers.JudgeLine). Otherwise, and wherever Postgres keeps no counts, it reads the project
// again and judges that read. Either way the answer is recorded as the pass's last judgement, so a
// second caller at the pass's end gets the same judgement.
//
// The rows a pass writes after this — the block's own row and its state event, a controller
// notice — are no input of any judgement: the block's table is not among the tables a judgement
// reads, and the only outbox rows a judgement reads are the starts the project owes
// (record.Store.OwedStarts), which no such write is. That is why the pass's end judges once and
// hands the one judgement to each of its readers (endPass) rather than asking this again after
// each write.
func (a *Admission) finalJudgement(ctx context.Context, tx pgx.Tx) (*passJudgement, error) {
	if last := a.last; last != nil && last.tx == tx && last.counted {
		writes, counted, err := a.store.JudgedWrites(ctx, tx)
		if err != nil {
			return nil, err
		}
		if counted && writes == last.writes {
			if last.judged {
				return last, nil
			}
			return a.judge(ctx, tx, last.passRead)
		}
	}
	read, err := a.readPass(ctx, tx)
	if err != nil {
		return nil, err
	}
	return a.judge(ctx, tx, read)
}

// admission is the admission judgement of j under cap (blockers.AdmissionOf): the block and its
// parts, read from j alone.
func (j *passJudgement) admission(cap int) blockers.AdmissionJudgement {
	return blockers.AdmissionOf(j.issues, record.OwnSlots(j.issues, j.slots), j.rows, j.judgedFacts, j.line, j.dropped, cap)
}
