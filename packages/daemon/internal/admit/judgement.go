package admit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type passRead struct {
	tx      pgx.Tx
	writes  int64
	counted bool
	issues  []record.Issue
	slots   []record.Slot
	facts   record.LineFacts
}

type passJudgement struct {
	passRead
	judged      bool
	rows        map[string]blockers.Row
	judgedFacts record.LineFacts
	line        []record.LineEntry
	dropped     []record.HeldIssue
}

func (a *Admission) readPass(ctx context.Context, tx pgx.Tx) (passRead, error) {
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	issues, slots, facts, err := a.reread(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	return passRead{tx: tx, writes: writes, counted: counted, issues: issues, slots: slots, facts: facts}, nil
}

func (a *operation) judged(read passRead, rows map[string]blockers.Row, facts record.LineFacts, line []record.LineEntry, dropped []record.HeldIssue) *passJudgement {
	a.last = &passJudgement{passRead: read, judged: true, rows: rows, judgedFacts: facts, line: line, dropped: dropped}
	return a.last
}

func (a *operation) judge(ctx context.Context, tx pgx.Tx, read passRead) (*passJudgement, error) {
	rows, facts, line, dropped, err := blockers.JudgeLine(ctx, tx, a.store, a.project, read.issues, record.OwnSlots(read.issues, read.slots), read.facts, nil, a.now())
	if err != nil {
		return nil, err
	}
	return a.judged(read, rows, facts, line, dropped), nil
}

func (a *operation) finalJudgement(ctx context.Context, tx pgx.Tx) (*passJudgement, error) {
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

func (a *operation) lastStands(ctx context.Context, tx pgx.Tx) (bool, error) {
	last := a.last
	if last == nil || last.tx != tx || !last.counted {
		return false, nil
	}
	writes, counted, err := a.store.JudgedWrites(ctx, tx)
	return err == nil && counted && writes == last.writes, err
}

func (a *operation) standingRead(ctx context.Context, tx pgx.Tx) (passRead, error) {
	stands, err := a.lastStands(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	if stands {
		return a.last.passRead, nil
	}
	return a.readPass(ctx, tx)
}

func (j *passJudgement) admission(cap int) blockers.AdmissionJudgement {
	return blockers.AdmissionOf(j.issues, record.OwnSlots(j.issues, j.slots), j.rows, j.judgedFacts, j.line, j.dropped, cap)
}

func (j *passJudgement) slotWaiters() []string {
	return blockers.SlotWaiters(j.line, blockers.Blocked(j.rows, j.issues, j.line, j.judgedFacts))
}
