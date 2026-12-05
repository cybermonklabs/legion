package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// passRead is one read of what an admission pass judges (readPass): the project's live records,
// every project's slots and the line facts over those records, beside the transaction it was taken
// in and how many rows that transaction had written to the tables a judgement reads once the read
// finished (record.Store.JudgedWrites). The count includes deferred returns
// and gate marks made by readPass. A later write in the transaction changes
// the count. A read in another transaction cannot stand in this one.
type passRead struct {
	tx      pgx.Tx
	writes  int64
	counted bool
	issues  []record.Issue
	slots   []record.Slot
	facts   record.LineFacts
}

// lineJudgement is a pass's read (passRead) and, when judged is set, the judgement of the line the
// pass made over it (blockers.JudgeLine): its mirror rows, its facts as the judgement filled them,
// its line and the rows the line left behind. The read's slots are every project's; the line was
// judged over the project's own among them (record.OwnSlots).
type lineJudgement struct {
	passRead
	judged      bool
	rows        map[string]blockers.Row
	judgedFacts record.LineFacts
	line        []record.LineEntry
	dropped     []record.HeldIssue
}

// readPass resumes deferred child returns and then marks roots that hold their own gates.
// It records the write count after both, so finalJudgement can detect writes after this read.
func (a *Admission) readPass(ctx context.Context, tx pgx.Tx) (passRead, error) {
	issues, slots, facts, err := a.readShared(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	// A return recorded during a counted ancestor stop must not start until the
	// stop is gone. Resume it before a pass can mistake the child for a root.
	for {
		resumed := false
		for _, issue := range issues {
			if issue.Phase == phase.Done || issue.Parent == nil || issue.StatusOwner != 0 || !record.OutOfWorkflow(issue.Status) ||
				!record.InWorkStatus(issue.DispatchStatus) || !facts.Chains.Chain(issue.Key).Known() ||
				facts.Chains.PendingAncestorStop(issue.Key) {
				continue
			}
			queued, err := a.store.CountedStatusWriteQueued(ctx, tx, issue.Key)
			if err != nil {
				return passRead{}, err
			}
			if queued {
				// The record kept its stop, either by counting it or by queuing a set-back.
				continue
			}
			if err := a.engine.ReturnToWork(ctx, tx, issue, workflow.RecordedFact(issue, issue.DispatchStatus), workflow.ReturnOptions{}); err != nil {
				return passRead{}, err
			}
			resumed = true
		}
		if !resumed {
			break
		}
		issues, slots, facts, err = a.readShared(ctx, tx)
		if err != nil {
			return passRead{}, err
		}
	}
	// A root in Legion's work keeps its gate if it later gets a parent in work.
	// A root exposed by a pending unlink receives a provisional mark until the unlink settles.
	// An issue out of work receives neither mark.
	var roots []string
	var provisional map[int64][]string
	for _, issue := range issues {
		if issue.HoldsGate || !record.InLegionsWork(issue) || !facts.Chains.IsRoot(issue.Key) || facts.Chains.PendingAncestorStop(issue.Key) {
			continue
		}
		links := facts.Chains.Chain(issue.Key).Links
		if owner := provisionalGateOwner(facts.Chains, links); owner != 0 {
			if provisional == nil {
				provisional = make(map[int64][]string)
			}
			provisional[owner] = append(provisional[owner], issue.Key)
		} else if len(links) == 0 || issue.StatusOwner == 0 || record.InWorkStatus(issue.DispatchStatus) {
			// A member's unconfirmed return can outlive a person's stop of
			// its parent. That window does not make the member a root.
			roots = append(roots, issue.Key)
		}
	}
	if len(roots) > 0 {
		if err := a.store.MarkHoldsGate(ctx, tx, roots); err != nil {
			return passRead{}, fmt.Errorf("mark the roots that hold their own gate: %w", err)
		}
	}
	for owner, keys := range provisional {
		if err := a.store.MarkProvisionalGates(ctx, tx, keys, owner); err != nil {
			return passRead{}, err
		}
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	return passRead{tx: tx, writes: writes, counted: counted, issues: issues, slots: slots, facts: facts}, nil
}

// provisionalGateOwner returns the first live unlink that exposed a root, or zero.
func provisionalGateOwner(chains *record.Chains, links []string) int64 {
	for _, ancestor := range links {
		if parent, ok := chains.Record(ancestor); ok && parent.StatusUnlink && record.InWorkStatus(parent.DispatchStatus) {
			return parent.StatusOwner
		}
	}
	return 0
}

// judged records, as this pass's last judgement, the judgement of the line JudgeLine answered over
// read (rows, facts, line and dropped), and answers it.
func (a *Admission) judged(read passRead, rows map[string]blockers.Row, facts record.LineFacts, line []record.LineEntry, dropped []record.HeldIssue) *lineJudgement {
	a.last = &lineJudgement{passRead: read, judged: true, rows: rows, judgedFacts: facts, line: line, dropped: dropped}
	return a.last
}

// judge judges the line over read (blockers.JudgeLine) and records the judgement as this pass's
// last (judged).
func (a *Admission) judge(ctx context.Context, tx pgx.Tx, read passRead) (*lineJudgement, error) {
	rows, facts, line, dropped, err := blockers.JudgeLine(ctx, tx, a.store, a.project, read.issues, record.OwnSlots(read.issues, read.slots), read.facts, nil)
	if err != nil {
		return nil, err
	}
	return a.judged(read, rows, facts, line, dropped), nil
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
func (a *Admission) finalJudgement(ctx context.Context, tx pgx.Tx) (*lineJudgement, error) {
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
func (j *lineJudgement) admission(cap int) blockers.AdmissionJudgement {
	return blockers.AdmissionOf(j.issues, record.OwnSlots(j.issues, j.slots), j.rows, j.judgedFacts, j.line, j.dropped, cap)
}
