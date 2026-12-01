package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The daemon starts a P0 issue outside the cap since R10 reached it in cybermonklabs/legion#5488:
// the rule it is built with (MainRule), and the zero rule that names none, start one there. The
// rules the recorded windows' daemons ran and before-p0 start none (StartsNow off), so a P0 issue
// under them waits for a slot of the cap as any issue does.
func TestTheDaemonStartsAP0OutsideTheCapAndTheRecordedRulesDoNot(t *testing.T) {
	urgent := Issue{Key: "ACME-1", Priority: P0}
	if !MainRule.StartsNow || !MainRule.StartsOutsideCap(urgent) || !(SlotRule{}).StartsOutsideCap(urgent) {
		t.Errorf("the daemon's own rule starts no P0 issue outside the cap (StartsNow %t), and it starts one since cybermonklabs/legion#5488",
			MainRule.StartsNow)
	}
	for _, rule := range append(recordedRules(), beforeP0()) {
		if rule.StartsOutsideCap(urgent) {
			t.Errorf("the rule %q starts a P0 issue outside the cap (StartsNow %t), want none", rule.Name, rule.StartsNow)
		}
	}
}

// The daemon's own rule keeps a slot in accepting, retro and merging only with a live binding of
// the effective review approval of the issue's head, and a bound parent gives its slot back while
// held before its retro (BindsPastReview). A rule with that choice off decides by the phase alone,
// so its list (KeepsSlotIn) is its whole answer there.
func TestTheDaemonsRuleKeepsASlotPastTheReviewOnlyWithABinding(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "ACME-1", Tree: "ACME-1", Generation: 1, Phase: phase.Accepting}
	held := issue
	held.Phase = phase.Held
	held.Hold = &Hold{From: phase.Retro, Reason: HoldForChildren}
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
	held.SlotBinding = binding
	if MainRule.KeepsSlotAt(held, StandsAt(held)) {
		t.Error("main keeps the slot of a bound parent held before its retro")
	}
}

// The daemon holds an issue's acceptance for an open Dispatch child of it and for a root resting
// on its approval since cybermonklabs/legion#4592 brought both holds: the rule it is built with
// (MainRule) and the zero rule that names none hold it (OpenChildHoldsAcceptance).
func TestTheDaemonsRuleHoldsTheAcceptanceForAnOpenChild(t *testing.T) {
	t.Parallel()
	if !MainRule.OpenChildHoldsAcceptance || !(SlotRule{}).OrMain().OpenChildHoldsAcceptance {
		t.Errorf("the daemon's own rule holds no acceptance for an open child, and it holds one since cybermonklabs/legion#4592")
	}
}

// The daemon opens the retro after the close of an issue whose newest run started and had no retro,
// and keeps a retro under way at a close for its agent, since cybermonklabs/legion#5630 brought it:
// the rule it is built with (MainRule) and the zero rule that names none do (RetroAfterClose).
// Workflow's TestARecordedRuleOpensNoRetroAfterAClose holds a close under a rule with it off.
func TestTheDaemonsRuleOpensTheRetroAfterAClose(t *testing.T) {
	t.Parallel()
	if !MainRule.RetroAfterClose || !(SlotRule{}).OrMain().RetroAfterClose {
		t.Errorf("the daemon's own rule opens no retro after a close, and it opens one since cybermonklabs/legion#5630")
	}
}

// The daemon leaves the tester's and the reviewer's round to go on at a head a confirmed conflict
// holds, withdraws the implementer's ask on a move into either phase, and excuses a move from the
// pair's count, its hooks and review_round_cap only for an open ask of a merge forward, since
// cybermonklabs/legion#6233 brought it: the rule it is built with (MainRule) and the zero rule that
// names none do (ConflictDefersForRound). Workflow's TestARecordedRuleActsOnAConflictInTheRound
// holds a conflict under a rule with it off.
func TestTheDaemonsRuleDefersAConflictForTheRound(t *testing.T) {
	t.Parallel()
	if !MainRule.ConflictDefersForRound || !(SlotRule{}).OrMain().ConflictDefersForRound {
		t.Errorf("the daemon's own rule defers no conflict for the round, and it defers one since cybermonklabs/legion#6233")
	}
}
