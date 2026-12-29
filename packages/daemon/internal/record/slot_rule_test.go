package record

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestTheDaemonStartsAP0OutsideTheCapAndBeforeP0DoesNot(t *testing.T) {
	t.Parallel()
	urgent := Issue{Key: "ACME-1", Priority: P0}
	if !MainRule.StartsNow || !MainRule.StartsOutsideCap(urgent) || !(SlotRule{}).StartsOutsideCap(urgent) {
		t.Errorf("the daemon's own rule starts no P0 issue outside the cap (StartsNow %t), want it to start one",
			MainRule.StartsNow)
	}
	if rule := beforeP0(); rule.StartsOutsideCap(urgent) {
		t.Errorf("the rule %q starts a P0 issue outside the cap (StartsNow %t), want none", rule.Name, rule.StartsNow)
	}
}

func TestTheDaemonsRuleKeepsASlotPastTheReviewOnlyWithABinding(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "ACME-1", Tree: "ACME-1", Generation: 1, Phase: phase.Accepting}
	held := issue
	held.Phase = phase.Held
	held.Hold = &Hold{From: phase.Retro, Reason: HoldTaskStopped}
	byPhase := ruleWith("main with a slot past the review by phase alone", func(rule *SlotRule) { rule.BindsPastReview = false })
	for _, standing := range []Issue{issue, held} {
		at := StandsAt(standing)
		if !byPhase.KeepsSlotAt(standing, at) {
			t.Errorf("%s gives back an unbound issue's slot at %s (standing in %s), want the phase alone to keep it", byPhase.Name, at, standing.Phase)
		}
	}
	binding := &SlotBinding{Tree: issue.Tree, Generation: issue.Generation}
	for _, at := range []phase.Phase{phase.Accepting, phase.Retro, phase.Merging} {
		issue.Phase, issue.SlotBinding = at, nil
		if MainRule.KeepsSlotAt(issue, at) {
			t.Errorf("main keeps an unbound issue's slot in %s", at)
		}
		issue.SlotBinding = binding
		if !MainRule.KeepsSlotAt(issue, at) {
			t.Errorf("main gives a bound issue's slot back in %s", at)
		}
	}
	if MainRule.KeepsSlotAt(held, StandsAt(held)) {
		t.Error("main keeps the slot of an unbound issue held from its retro")
	}
	held.SlotBinding = binding
	if !MainRule.KeepsSlotAt(held, StandsAt(held)) {
		t.Error("main gives back the slot of a bound issue held from its retro")
	}
}
