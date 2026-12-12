package sim

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// SlotDemand is what the rule and available state prove about a stand's slot requirement.
// Both unknown states remain waiters when slotless and waiting; only SlotExempt excludes one.
type SlotDemand uint8

const (
	// SlotUnknown is unavailable rule state, including an opaque caller's admission rule.
	SlotUnknown SlotDemand = iota
	// SlotRequired is work whose phase and known state require a slot.
	SlotRequired
	// SlotExempt is work whose rule and known state prove it needs no slot.
	SlotExempt
	// SlotBindingUnknown is recorded past-review work under a binding rule. The window holds
	// neither its binding nor its owed-start state, so no absence of a slot proves exemption.
	SlotBindingUnknown
)

// DemandDiagnostic is R3 metadata, never an R4 measurement. A scorecard gives the issue-hours
// over its own span; a run report also gives the record's first-day exposure, where applicable.
type DemandDiagnostic struct {
	UnknownBindingIssueHours float64           `json:"unknownBindingIssueHours"`
	FirstDay                 *DemandDiagnostic `json:"firstDay,omitempty"`
	Warning                  string            `json:"warning,omitempty"`
}

const unknownBindingWarning = "Assumption 33: recorded binding and owed-start state are unavailable; slotless waiting work past review is counted conservatively, so slot demand, priority-taken pairs and waiting-pod hours can run high."

// slotPhase keeps completed merge work distinct from a runnable merging visit. Under the live
// rule an exhausted merged run waits in verifying, without ending its generation's permission.
// A queue obligation or remaining work, including a retro beside the merge, still needs its row.
func (r *run) slotPhase(iss *issueRun) phase.Phase {
	inPhase := iss.standsAt()
	if !r.shaped || !r.rule.continuation || !iss.workOver() || iss.inQueue > 0 {
		return inPhase
	}
	stage := iss.current()
	if stage == nil || stage.entering() {
		return inPhase
	}
	for at := len(stage.pieces) - 1; at >= 0; at-- {
		ended := &stage.pieces[at]
		if ended.phase == phase.Retro {
			continue
		}
		if ended.merged {
			return phase.Verifying
		}
		break
	}
	return inPhase
}

// slotDemand uses the run's actual rule and binding. WaitKind is deliberately absent from the
// rule state: a slot given back for a link wait is still demanded, even while it blocks reading (a).
func (r *run) slotDemand(iss *issueRun) SlotDemand {
	if !r.shaped {
		return SlotUnknown
	}
	inPhase := r.slotPhase(iss)
	if r.stoppedForChildren(iss) {
		inPhase = phase.AwaitingChildren
	}
	_, held := r.retroHold(iss)
	state := IssueState{
		Phase: inPhase, Bound: iss.bound, HeldForChildren: held,
		Ready: iss.ready, TreeStopped: r.treeStopped(r.treeOf(iss)),
	}
	if r.rule.givesBack(state) {
		return SlotExempt
	}
	return SlotRequired
}

// recordedDemand applies only exemptions proved by the recorded rule and facts. Its rule map
// is shared by every course of the timeline, not rebuilt per issue or per stint. inPhase is the
// caller's reading of stood.in(at); recordedReady still reads stood for the current merging visit.
// root is the tree treeAt reads the issue in at at. recordedDemand reads it only under a known
// rule, and root is "" under an unknown one, so a caller that also places the issue in the line
// reuses it (recordPlace) rather than walking the tree again.
func recordedDemand(w window.Window, rules map[string]slotRule, in *window.Issue, stood phases, inPhase phase.Phase, at time.Time) (demand SlotDemand, root string) {
	rule, known := recordedRuleAt(w, rules, at)
	if !known {
		return SlotUnknown, ""
	}
	root = treeAt(w, in.Key, at)
	if above := w.Issues[root]; above != nil && leftByRecord(above, at) {
		return SlotExempt, root
	}
	if inPhase == "" {
		return SlotUnknown, root
	}
	if !rule.keepsSlot(inPhase) || (rule.releaseAtReady && inPhase == phase.Merging && recordedReady(in, stood, at)) {
		return SlotExempt, root
	}
	if rule.bindsPastReview && pastReviewSlotPhase(inPhase) {
		return SlotBindingUnknown, root
	}
	return SlotRequired, root
}

// recordedReady reads a ready mark of the current merging visit, never one from an earlier
// visit or generation. Marks and phase boundaries are also boundaries of the recorded course.
func recordedReady(in *window.Issue, stood phases, at time.Time) bool {
	var began time.Time
	for i, from := range stood.from {
		if from.After(at) {
			break
		}
		if stood.what[i] == phase.Merging {
			began = from
		}
	}
	for _, ready := range in.Timeline.Ready {
		if !ready.Before(began) && !ready.After(at) {
			return true
		}
	}
	return false
}

// DemandDiagnostics keeps the first day's metadata alongside the whole span without turning
// it into an extra measurement or losing the scorecard's separately clipped first day.
func (card Scorecard) DemandDiagnostics() DemandDiagnostic {
	diagnostic := card.R3
	if card.FirstDay != nil {
		day := card.FirstDay.R3
		diagnostic.FirstDay = &day
	}
	return diagnostic
}

// RecordedDemandDiagnostics needs a timeline reading only where a known binding rule can
// expose unavailable binding state. Non-binding rules prove zero exposure, including all
// three frozen releases, although the oldest keeps slots past review until its ready mark.
func RecordedDemandDiagnostics(w window.Window) DemandDiagnostic {
	for _, rule := range recordedRules(w, Rules) {
		if rule.bindsPastReview {
			return Score(w).DemandDiagnostics()
		}
	}
	var diagnostic DemandDiagnostic
	if w.To.Sub(w.From) > firstDay {
		diagnostic.FirstDay = &DemandDiagnostic{}
	}
	return diagnostic
}
