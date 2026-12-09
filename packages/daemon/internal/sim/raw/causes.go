package raw

import (
	"slices"
	"strings"
)

// Send-back cause vocabulary, shared between the reader and the simulator's measures.
const (
	CauseReviewChanges       = "review_changes"
	CauseSendBack            = "send_back"
	CauseConflict            = "conflict"
	CauseRedChecksOrConflict = "red_checks_or_conflict"
	CauseTestFailed          = "test_failed"
	CauseQueueDrop           = "queue_drop"
	CauseOtherBackward       = "other_backward"
)

// Workflow phases as written in daemon log lines.
const (
	PhaseAdmitted       Phase = "admitted"
	PhaseAwaitingPerson Phase = "awaiting_person"
	PhasePlanning       Phase = "planning"
	PhaseImplementing   Phase = "implementing"
	PhaseTesting        Phase = "testing"
	PhaseReviewing      Phase = "reviewing"
	// PhaseStep is a step of a role the deployment defines, which stands outside the forward
	// line of the working phases and which the daemon's own rule keeps a slot in.
	PhaseStep          Phase = "step"
	PhaseAccepting     Phase = "accepting"
	PhaseRetro         Phase = "retro"
	PhaseMerging       Phase = "merging"
	PhaseAwaitingMerge Phase = "awaiting_merge"
	PhaseDone          Phase = "done"
	PhaseHeld          Phase = "held"
)

// Workflow triggers as written in daemon log lines.
const (
	TriggerGateOpened          Trigger = "gate_opened"
	TriggerPlannerCompleted    Trigger = "planner_completed"
	TriggerImplementationReady Trigger = "implementation_ready"
	TriggerTesterPassed        Trigger = "tester_passed"
	TriggerTesterFailed        Trigger = "tester_failed"
	TriggerReviewApproved      Trigger = "review_approved"
	TriggerReviewRejected      Trigger = "review_rejected"
	TriggerRetroCompleted      Trigger = "retro_completed"
	TriggerSignOff             Trigger = "sign_off"
	TriggerPullRequestMerged   Trigger = "pull_request_merged"
	TriggerBackward            Trigger = "backward"
	TriggerConflict            Trigger = "conflict"
	TriggerChecksRed           Trigger = "checks_red"
	TriggerReady               Trigger = "ready"
)

// phaseOrder is the forward line of the seven working phases, matching internal/phase.Order.
var phaseOrder = []Phase{
	PhasePlanning,
	PhaseImplementing,
	PhaseTesting,
	PhaseReviewing,
	PhaseAccepting,
	PhaseRetro,
	PhaseMerging,
}

func foldPhase(p Phase) Phase {
	if p == PhaseAwaitingMerge {
		return PhaseMerging
	}
	return p
}

func movesBack(from, to Phase) bool {
	toIdx := slices.Index(phaseOrder, to)
	return toIdx >= 0 && toIdx < slices.Index(phaseOrder, from)
}

func beforeReview(p Phase) bool {
	return p == PhaseAdmitted || p == PhasePlanning || p == PhaseImplementing || p == PhaseTesting || p == PhaseReviewing
}

// MeasuredPhase says whether a phase can open a measured wait on a blocked_by link.
// An open wait survives later phase advancement until flight or its last unfinished blocker ends.
func MeasuredPhase(p Phase) bool {
	return beforeReview(p) || p == PhaseAwaitingChildren
}

// phaseRole is the role that works a phase, the mapping internal/phase.RoleFor holds: retro is
// the implementer's second phase, admitted and accepting the architect's, and a phase no role
// works has none.
func phaseRole(p Phase) Role {
	switch p {
	case PhaseAdmitted, PhaseAccepting:
		return "architect"
	case PhasePlanning:
		return "planner"
	case PhaseImplementing, PhaseRetro:
		return "implementer"
	case PhaseTesting:
		return "tester"
	case PhaseReviewing:
		return "reviewer"
	case PhaseMerging:
		return "merger"
	default:
		return ""
	}
}

func workerPhase(p Phase) bool {
	role := phaseRole(p)
	return role != "" && role != "architect"
}

// OutOfWorkflow says whether a Dispatch status stands out of Legion's workflow: an issue at
// triage, backlog, icebox or done is none the daemon works.
func OutOfWorkflow(status string) bool {
	switch status {
	case "triage", "backlog", "icebox", "done":
		return true
	}
	return false
}

// StartsGeneration says whether an issue event that sets status, over the status previous the
// issue's event before it set ("" where none did), starts a generation of the issue's tree: a
// todo from no status or from one out of the workflow. A todo over a status in the workflow, the
// retry of a held root among them, starts none.
func StartsGeneration(previous, status string) bool {
	return status == "todo" && (previous == "" || OutOfWorkflow(previous))
}

// hasLegionLabel says whether labels hold the label that hands an issue to Legion. Dispatch keeps
// a label's case as it was typed and holds labels differing only in case as one label, so the
// match ignores case, as the daemon's dispatch.CarriesLegionLabel does.
func hasLegionLabel(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, "legion") })
}

// causeOf classifies a backward phase move from its trigger, source phase and whether a merge
// queue drop occurred during that visit to merging.
func causeOf(trigger Trigger, from, to Phase, drop string) (string, bool) {
	if !movesBack(from, to) {
		return "", false
	}
	switch trigger {
	case TriggerReviewRejected:
		return CauseReviewChanges, true
	case TriggerTesterFailed:
		return CauseTestFailed, true
	case TriggerConflict:
		return CauseConflict, true
	case TriggerChecksRed:
		return CauseRedChecksOrConflict, true
	case TriggerBackward:
		switch from {
		case PhaseMerging:
			if drop != "" {
				return CauseQueueDrop, true
			}
			return CauseSendBack, true
		case PhaseAccepting, PhaseRetro:
			return CauseSendBack, true
		case PhasePlanning, PhaseImplementing, PhaseTesting, PhaseReviewing:
			return CauseOtherBackward, true
		}
	}
	return "", false
}

// isPassMove reports whether trigger is a move made by the admission pass itself rather than a
// worker completing its segment.
func isPassMove(trigger Trigger) bool {
	return trigger == TriggerGateOpened || trigger == TriggerChildrenOpen || trigger == TriggerChildrenDone
}

// isKnownTrigger reports whether trigger is a known workflow trigger.
func isKnownTrigger(trigger Trigger) bool {
	switch trigger {
	case TriggerGateOpened, TriggerPlannerCompleted, TriggerImplementationReady,
		TriggerTesterPassed, TriggerTesterFailed, TriggerReviewApproved, TriggerReviewRejected,
		TriggerRetroCompleted, TriggerSignOff, TriggerPullRequestMerged, TriggerBackward,
		TriggerConflict, TriggerChecksRed, TriggerReady, TriggerChildrenOpen, TriggerChildrenDone:
		return true
	}
	return false
}
