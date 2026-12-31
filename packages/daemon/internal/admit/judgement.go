package admit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type passRead struct {
	tx           pgx.Tx
	writes       int64
	counted      bool
	issues       []record.Issue
	slots        []record.Slot
	reservations slotReservations
	facts        record.LineFacts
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
	pending, err := a.readSlotReservations(ctx, tx)
	if err != nil {
		return passRead{}, err
	}
	return passRead{tx: tx, writes: writes, counted: counted, issues: issues, slots: slots, reservations: pending, facts: facts}, nil
}

func (a *operation) judged(read passRead, rows map[string]blockers.Row, facts record.LineFacts, line []record.LineEntry, dropped []record.HeldIssue) *passJudgement {
	a.last = &passJudgement{passRead: read, judged: true, rows: rows, judgedFacts: facts, line: line, dropped: dropped}
	return a.last
}

func (a *operation) judge(ctx context.Context, tx pgx.Tx, read passRead) (*passJudgement, error) {
	rows, facts, line, dropped, err := a.judgeAdmissionLine(ctx, tx, read.issues, read.slots, read.reservations, read.facts, nil)
	if err != nil {
		return nil, err
	}
	return a.judged(read, rows, facts, line, dropped), nil
}

func (a *operation) judgeAdmissionLine(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	pending slotReservations, facts record.LineFacts, rows map[string]blockers.Row,
) (map[string]blockers.Row, record.LineFacts, []record.LineEntry, []record.HeldIssue, error) {
	if a.taskAdmission != nil {
		facts.TaskIssueWaits = make(map[string][]string, len(issues))
		facts.ReadyTaskWork = make(map[string]bool)
		for _, issue := range issues {
			read, known := knownTaskAdmission(ctx, issue)
			if known && dispatch.NoRouteAtV2(read.err) {
				continue
			}
			var waiting []string
			if known && read.err == nil {
				waiting = read.facts.BlockedBy
				localParent := intake.ParentKey(issue.Parent)
				root := issue.Key == issue.Tree
				if read.readyTaskWork && read.facts.Eligible && issue.Status != "todo" &&
					(root && read.boundParent == "" && issue.HandedOver ||
						!root && read.boundParent != "" && read.boundParent == localParent) {
					facts.ReadyTaskWork[issue.Key] = true
				}
			}
			facts.TaskIssueWaits[issue.Key] = waiting
		}
	}
	projected, moved := a.projectCheckedPromotions(ctx, issues, pending)
	rows, facts, line, held, err := blockers.JudgeLineForAdmission(ctx, tx, a.store, a.project, projected,
		record.OwnSlots(issues, slots), facts, rows, a.now(), a.taskAdmissionLine(ctx))
	for i := range line {
		if issue, found := moved[line[i].Issue.Key]; found {
			line[i].Issue = issue
		}
	}
	return rows, facts, line, held, err
}

func (a *operation) taskAdmissionLine(ctx context.Context) func(record.Issue) bool {
	if a.taskAdmission == nil {
		return nil
	}
	return func(issue record.Issue) bool {
		if issue.Phase != phase.Admitted {
			return false
		}
		if read, known := knownTaskAdmission(ctx, issue); known {
			return read.err == nil && read.facts.Eligible
		}
		// A rank answer orders the issue. Promotion still owes a current eligibility read.
		return slices.Contains(a.rankedStarting, issue.Key)
	}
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
