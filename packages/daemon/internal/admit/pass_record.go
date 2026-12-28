package admit

import (
	"context"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
		if a.slotGiven != nil {
			for _, slot := range given {
				a.slotGiven(slot.Issue)
			}
		}
	})
}

const PassMovedSlotsLine = "admission: a pass moved slots"

func releaseReason(issue, root record.Issue, running bool) record.SlotTakenReason {
	switch {
	case root.Lingers():
		return record.TakenTreeLingers
	case !running || !record.InWorkflow(issue):
		return record.TakenOutOfWork
	case record.StandsAt(issue) == phase.AwaitingChildren:
		return record.TakenChildrenWait
	}
	return record.TakenPastReview
}

func waitReason(issue string, waits record.StartedWait, facts record.LineFacts) record.SlotTakenReason {
	if len(waits.Issues) == 0 {
		return record.TakenDeclaredWait
	}
	if !facts.Rule.OrMain().LinkWaitGivesBack {
		return record.TakenChildrenWait
	}
	open := facts.ChildWaits[issue].Open
	for _, key := range waits.Issues {
		if !slices.ContainsFunc(open, func(child record.OpenChild) bool { return child.Key == key }) {
			return record.TakenLinkWait
		}
	}
	return record.TakenChildrenWait
}
