package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

type SlotRule struct {
	Name              string
	KeepsSlotIn       []phase.Phase
	BindsPastReview   bool
	LinkWaitGivesBack bool
	Order             LineOrder
	StartsNow         bool
	Signals           signals.Mode
}

type LineOrder string

const (
	LineReturnedOldestFirst LineOrder = "returned_oldest_first"
	LineReturnedByRank      LineOrder = "returned_by_rank"
)

var MainRule = SlotRule{
	Name: "main",
	KeepsSlotIn: []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing, phase.Testing,
		phase.Reviewing, phase.Step, phase.Accepting, phase.Retro, phase.Merging, phase.Held},
	BindsPastReview:   true,
	LinkWaitGivesBack: true,
	Order:             LineReturnedOldestFirst,
	StartsNow:         true,
}

func (r SlotRule) OrMain() SlotRule {
	if r.Name == "" {
		return MainRule
	}
	return r
}

func (r SlotRule) PhaseKeepsSlot(at phase.Phase) bool {
	return slices.Contains(r.OrMain().KeepsSlotIn, at)
}

var pastReviewSlotPhases = [...]phase.Phase{phase.Accepting, phase.Retro, phase.Merging}

func PastReviewSlotPhase(at phase.Phase) bool {
	return slices.Contains(pastReviewSlotPhases[:], at)
}

func (r SlotRule) KeepsSlotAt(issue Issue, at phase.Phase) bool {
	r = r.OrMain()
	if !r.PhaseKeepsSlot(at) {
		return false
	}
	if !r.BindsPastReview || !PastReviewSlotPhase(at) {
		return true
	}
	return issue.LiveSlotBinding() != nil && !(at == phase.Retro && HeldForChildren(issue))
}

func (r SlotRule) KeepsSlot(issue Issue) bool {
	return InWorkflow(issue) && r.KeepsSlotAt(issue, StandsAt(issue))
}

func (r SlotRule) NeedsSlot(issue, root Issue, live bool) bool {
	return live && !root.Lingers() && r.KeepsSlot(issue)
}

func (r SlotRule) InSlotlessPhase(issue Issue) bool {
	at := StandsAt(issue)
	return slices.Contains(phase.Order, at) && !r.KeepsSlotAt(issue, at)
}

func (r SlotRule) SignalsLet(kind signals.PassKind, s signals.Snapshot, capped, ceiling int) signals.Verdict {
	return signals.Decide(r.OrMain().Signals.Or(s.Mode), kind, s, capped, ceiling)
}
