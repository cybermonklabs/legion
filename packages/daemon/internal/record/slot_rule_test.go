package record

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// ruleWith is MainRule under name with change applied to it, its phases a copy so no change
// reaches MainRule's own: the one way a test of this package builds a rule other than the daemon's.
func ruleWith(name string, change func(*SlotRule)) SlotRule {
	rule := MainRule
	rule.Name = name
	rule.KeepsSlotIn = slices.Clone(MainRule.KeepsSlotIn)
	change(&rule)
	return rule
}

// The daemon's own rule keeps a slot in accepting, retro and merging by the phase alone, with or
// without a binding of the effective review approval, and gives none to a run that waits on a
// person or a parent held before its retro: each of those waits reserves nothing.
func TestTheDaemonsRuleKeepsASlotPastTheReviewAndNoneForAWait(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "ACME-1", Tree: "ACME-1", Generation: 1}
	for _, at := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
		issue.Phase, issue.SlotBinding = at, nil
		if !MainRule.KeepsSlotAt(issue, at) || !(SlotRule{}).KeepsSlotAt(issue, at) {
			t.Errorf("main gives back an unbound run's slot in %s, want its phase alone to keep it", at)
		}
		issue.SlotBinding = &SlotBinding{Tree: issue.Tree, Generation: issue.Generation}
		if !MainRule.KeepsSlotAt(issue, at) {
			t.Errorf("main gives back a bound run's slot in %s", at)
		}
	}
	waiting := issue
	waiting.Phase, waiting.Awaiting = phase.AwaitingPerson, &Awaiting{Ask: "ask-1"}
	if MainRule.KeepsSlot(waiting) {
		t.Error("main keeps the slot of a run that waits on a person")
	}
	held := issue
	held.Phase = phase.Held
	held.Hold = &Hold{From: phase.Retro, Reason: HoldForChildren}
	if MainRule.KeepsSlotAt(held, StandsAt(held)) {
		t.Error("main keeps the slot of a parent held before its retro")
	}
}

// CapCounted counts one project's slot rows, each once, whatever the priority level of its issue:
// a P0 holder counts as a P3 holder does, and a slot whose issue the project's records do not hold
// is counted nowhere.
func TestTheCeilingCountsEverySlotRowOnceWhateverItsLevel(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	issues := []Issue{
		{Key: "ACME-1", Priority: P0},
		{Key: "ACME-2", Priority: P3},
		{Key: "ACME-3", Resolved: Resolved{Known: true, Priority: P0, From: "ACME-9"}},
		{Key: "ACME-4", Priority: P0},
	}
	slots := []Slot{{Issue: "ACME-1", Index: 0, AdmittedAt: at}, {Issue: "ACME-2", Index: 1, AdmittedAt: at},
		{Issue: "ACME-3", Index: 2, AdmittedAt: at}, {Issue: "OTHER-1", Index: 3, AdmittedAt: at}}
	for _, rule := range []SlotRule{MainRule, {}} {
		if got := rule.CapCounted(HoldersOf(issues, slots)); got != 3 {
			t.Errorf("%q counts %d rows, want 3: the project's three holders, P0 or not, and no other project's", rule.OrMain().Name, got)
		}
	}
}
