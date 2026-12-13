package texts

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the urgency rule of each notice and role-message kind that is not Med for
// every reader, and the variant words those rules read. Every other kind has no rule, and so is
// Med for every reader (UrgencyOf).

// The variant words of a child-status notice: the change of the child that it tells. The
// payload key is change (Variant.Change).
const (
	ChangeTodo            = "todo"
	ChangeStarted         = "started"
	ChangeJoined          = "joined"
	ChangeLeft            = "left"
	ChangeBeneathAccepted = "beneath-accepted"
	ChangeReparented      = "reparented"
)

// The variant words of a held notice: what held the issue. A checks-red notice of a held issue
// names what holds it with the same words, and with two more that no held notice names, since the
// daemon tells those holds in notices of their own (task-stopped, retro-held): HoldStoppedTask and
// HoldChildren. The payload key is hold (Variant.Hold).
const (
	// HoldFailure is the hold that a phase worker's failed claim puts the issue in.
	HoldFailure = "failure"
	// HoldEscalation is the hold that the architect escalated (retry_or_escalate).
	HoldEscalation = "escalation"
	// HoldCarried is the hold that admission tells a carried root's own architect of.
	HoldCarried = "carried"
	// HoldStoppedTask is the hold of a task that its owner or a failed step stopped.
	HoldStoppedTask = "stopped-task"
	// HoldChildren is the hold of a parent before its retro while issues beneath it are still in
	// the workflow.
	HoldChildren = "children"
)

// The variant words of a resting-root notice: the event of the resting root that it tells. The
// payload key is change (Variant.Change). RestingOpened is the root's first rest on the ancestor's
// approval in its generation, RestingPending a registration whose step waits on the ancestor's
// open approval request, RestingEnded the end, with no opening, of such a wait, RestingClosed the
// root's close as done, and RestingLeft its leave of the workflow any other way.
const (
	RestingOpened  = "opened"
	RestingPending = "pending"
	RestingEnded   = "ended"
	RestingClosed  = "closed"
	RestingLeft    = "left"
)

// phaseFinishedUrgency is Low for the architect where the daemon has already started the next
// phase: the phase of an implementer, a tester or a merger, a reviewer's request for changes (a
// move to implementing), the design gate's opening (a move out of admitted) and the architect's
// own backward move out of accepting. A move into accepting is Med whoever finished, since no
// worker runs there and the architect's acceptance is the next act (an owner's plan can put
// acceptance:owner right after the implementer or the tester, and a merger's move back goes
// there). So is a row that names no phase it moved to, whoever finished: this release names one in
// every row it writes (workflow's NoticeFor), and a row an earlier release queued names none, so
// it may stand for a move into accepting. The design gate's opening stays Low with or without one,
// since it moves the issue out of admitted to its task's first step, which no plan makes the
// owner's acceptance. A planner's phase and a reviewer's approval are Med.
func phaseFinishedUrgency(reader claim.Role, v Variant) Urgency {
	if reader != claim.RoleArchitect {
		return Med
	}
	switch {
	case v.Phase == phase.Admitted:
		return Low
	case v.To == "", v.To == phase.Accepting:
		return Med
	case v.Phase == phase.Step && (v.StepType == "implementation" || v.StepType == "testing"):
		return Low
	case v.Phase == phase.Step && v.StepType == "review" && v.Verdict == "fail":
		return Low
	case v.Phase == phase.Step && v.StepType != "":
		return Med
	case v.Role == claim.RoleImplementer, v.Role == claim.RoleTester, v.Role == claim.RoleMerger:
		return Low
	case v.Role == claim.RoleReviewer && v.To == phase.Implementing:
		return Low
	case v.Role == claim.RoleArchitect && v.Phase == phase.Accepting:
		return Low
	}
	return Med
}

// heldUrgency is Low for the architect where the hold records the architect's own escalation,
// and Med for every other hold and for the controller.
func heldUrgency(reader claim.Role, v Variant) Urgency {
	if reader == claim.RoleArchitect && v.Hold == HoldEscalation {
		return Low
	}
	return Med
}

// childStatusUrgency is Low for the architect where a child moved to todo, joined the tree or
// starts its first phase, and Med for every other change.
func childStatusUrgency(reader claim.Role, v Variant) Urgency {
	if reader != claim.RoleArchitect {
		return Med
	}
	switch v.Change {
	case ChangeTodo, ChangeJoined, ChangeStarted:
		return Low
	}
	return Med
}

// lowToArchitect is Low for the architect and Med for every other reader. It is the rule of three
// kinds. pr-merged. plan-not-taken, in both its meanings: the first step already runs the plan it
// took, so no work waits on the architect; a plan of an earlier owner it gives again with
// register_plan can wait for its next turn, and an issue whose experiment's group runs the default
// steps takes no plan from it at all. retro-held: the daemon starts the retro by itself when the
// last issue beneath the parent leaves the workflow, as a merged pull request's close waits for
// the issues it names.
func lowToArchitect(reader claim.Role, _ Variant) Urgency {
	if reader == claim.RoleArchitect {
		return Low
	}
	return Med
}

// checksRedUrgency is the checks-red notice's rule, read from the phase the issue stays in
// (Variant.Phase), what holds the issue (Variant.Hold) and the head the notice names
// (Variant.Head). For the architect it is Low while a worker holds that phase, since the daemon has
// already asked the role whose merge it is to merge the base forward (the implementer, or in
// merging the merger) and told any other worker of the phase to hold, and Med wherever no worker
// holds it: where the architect holds it itself (accepting), where no role does, and where the
// issue is held, which stays in the phase its hold came from while no worker works it, as the CI
// settlement's rule reads a held issue (ciSettledUrgency). A row that names no head is Med for the
// architect too, whatever its phase: this release names the head in every row it writes
// (ChecksRedRecord), and a row an earlier release queued names none and no hold either, so it may
// be of a held issue, whose architect must act on it. It is Med for every other reader.
func checksRedUrgency(reader claim.Role, v Variant) Urgency {
	if worker := phase.RoleFor(v.Phase); reader == claim.RoleArchitect && v.Head != "" && v.Hold == "" && worker != "" &&
		worker != claim.RoleArchitect {
		return Low
	}
	return Med
}

// restingRootUrgency is the resting-root notice's rule, read from the event it tells
// (Variant.Change). For the ancestor's architect it is Low where a root came to rest or to wait on
// the ancestor's approval (RestingOpened, RestingPending): the ancestor's sign-off and close wait
// for a resting root by themselves, and a person answers the request, so nothing waits on the
// architect. It is Med where the root stopped resting on the ancestor: it left the workflow
// (RestingClosed, RestingLeft), or the wait ended without opening (RestingEnded), which clears the
// root's basis (record.EndPendingBasis) so that the root no longer rests on the ancestor. Then the
// ancestor's sign-off, close and retro no longer wait for that root, and the architect may be
// waiting to act on them; the same holds for a row that names no event. It is Med for every other
// reader.
func restingRootUrgency(reader claim.Role, v Variant) Urgency {
	if reader != claim.RoleArchitect {
		return Med
	}
	switch v.Change {
	case RestingOpened, RestingPending:
		return Low
	}
	return Med
}

// ciSettledUrgency is the CI settlement's rule, read from the issue's phase (Variant.Phase) and
// the role of a running step where the issue stands, where the row names one (Variant.Role). The
// worker of the phase is that role where the row names it, and phase.RoleFor's role of the phase
// otherwise. For the architect it is Low while a worker that is not the architect holds the
// phase, and Med where none does (admitted, accepting, held, awaiting_person, and step where no
// role works a running step: dispatch://INFRA-3686/comment/f30fe5a6-adc6-419f-acdc-f6dc98b9960c).
// For another role it is Med where that role works the phase, which is phase.RoleFor's role or the
// role of a running step that Variant.Role names (a role the deployment defines at step), and Low
// otherwise.
func ciSettledUrgency(reader claim.Role, v Variant) Urgency {
	worker := phase.RoleFor(v.Phase)
	if reader == claim.RoleArchitect {
		if v.Role != "" {
			worker = v.Role
		}
		if worker != "" && worker != claim.RoleArchitect {
			return Low
		}
		return Med
	}
	if reader == worker || reader == v.Role {
		return Med
	}
	return Low
}
