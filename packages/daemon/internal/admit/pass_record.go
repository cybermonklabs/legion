package admit

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type passMoves struct {
	slots  int
	given  []record.SlotGiven
	taken  []record.SlotTaken
	passed []record.SlotPassed
}

func (m *passMoves) give(issue string, kind record.LineKind, inUse int) {
	m.giveBy(issue, kind.String(), inUse)
}

func (m *passMoves) giveBy(issue, kind string, inUse int) {
	m.given = append(m.given, record.SlotGiven{Issue: issue, Kind: kind})
	m.slots = inUse
}

func (m *passMoves) take(issue string, reason record.SlotTakenReason, inUse int) {
	m.taken = append(m.taken, record.SlotTaken{Issue: issue, Reason: reason})
	m.slots = inUse
}

func (m *passMoves) round() {
	m.passed = m.passed[:0]
}

func (m *passMoves) pass(candidate record.LineEntry, place int, reason record.SlotPassedReason) {
	m.passed = append(m.passed, record.SlotPassed{Issue: candidate.Issue.Key, Kind: candidate.Kind.String(),
		Place: place, Reason: reason})
}

func (a *Admission) logPassMoves(ctx context.Context, moves *passMoves) {
	if len(moves.given) == 0 && len(moves.taken) == 0 {
		return
	}
	slots, given, taken, passed := moves.slots, moves.given, moves.taken, moves.passed
	pg.OnCommit(ctx, func() {
		a.log.Info(PassMovedSlotsLine, "slots", slots, "cap", a.cap, "given", given, "taken", taken, "passed", passed)
	})
}

const PassMovedSlotsLine = "admission: a pass moved slots"

func releaseReason(issue, root record.Issue, running bool) record.SlotTakenReason {
	switch {
	case root.Lingers():
		return record.TakenTreeLingers
	case !running || !record.InWorkflow(issue):
		return record.TakenOutOfWork
	}
	return record.TakenPastReview
}
