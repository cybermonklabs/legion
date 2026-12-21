package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The daemon starts a P0 issue outside the cap: the rule it is built with (MainRule), and the zero
// rule that names none, start one there. before-p0 starts none (StartsNow off), so a P0 issue
// under it waits for a slot of the cap as any issue does.
func TestTheDaemonStartsAP0OutsideTheCapAndBeforeP0DoesNot(t *testing.T) {
	urgent := Issue{Key: "ACME-1", Priority: P0}
	if !MainRule.StartsNow || !MainRule.StartsOutsideCap(urgent) || !(SlotRule{}).StartsOutsideCap(urgent) {
		t.Errorf("the daemon's own rule starts no P0 issue outside the cap (StartsNow %t), want it to start one",
			MainRule.StartsNow)
	}
	if rule := beforeP0(); rule.StartsOutsideCap(urgent) {
		t.Errorf("the rule %q starts a P0 issue outside the cap (StartsNow %t), want none", rule.Name, rule.StartsNow)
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

// Dispatch backlog cancels eligibility, not the workflow: an issue parked in backlog, itself or
// through an ancestor, stays in the workflow and its work has not stopped (Stopped), so its claim
// and its evidence stand, but it takes no agents (WantsAgents) and keeps no slot (KeepsSlot) where
// its phase keeps one. Once Dispatch parks it no longer, the stop episode admission has still to
// return (Issue.BacklogAt) does not count against it: the line offers it its slot back, and the
// grant judges that by KeepsSlot.
func TestABackloggedIssueStaysInTheWorkflowAndKeepsNoSlot(t *testing.T) {
	t.Parallel()
	running := Issue{Key: "ACME-1", Tree: "ACME-1", Generation: 1, Phase: phase.Implementing, Status: "in_progress",
		DispatchStatus: "in_progress"}
	parked := running
	parked.DispatchStatus = "backlog"
	underParked := running
	underParked.AncestorInBacklog = true
	stoppedAt := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	returning := running
	returning.DispatchStatus, returning.BacklogAt, returning.BacklogStopped = "todo", &stoppedAt, true
	for _, tc := range []struct {
		name  string
		issue Issue
		wants bool
	}{
		{"at work", running, true},
		{"parked in backlog", parked, false},
		{"under an ancestor parked in backlog", underParked, false},
		{"returned to todo, its return not yet run", returning, true},
	} {
		if !InWorkflow(tc.issue) || Stopped(tc.issue) {
			t.Errorf("%s: InWorkflow %t, Stopped %t, want it in the workflow with its work not stopped", tc.name, InWorkflow(tc.issue), Stopped(tc.issue))
		}
		if got := WantsAgents(tc.issue); got != tc.wants {
			t.Errorf("%s: WantsAgents = %t, want %t", tc.name, got, tc.wants)
		}
		if got := MainRule.KeepsSlot(tc.issue); got != tc.wants {
			t.Errorf("%s: KeepsSlot = %t, want %t", tc.name, got, tc.wants)
		}
	}
}
