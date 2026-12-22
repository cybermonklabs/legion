package workflow

import (
	"fmt"
	"strings"
)

// The words the architect's texts over children carry, which record.StatusNotTakenYet,
// record.ChildStatusRule and intake.HeldParentRetroStarts hold for the daemon's other texts.
const (
	statusNotTakenYet = "Read the child in Dispatch for its status, and its Legion record (read_record) for why a todo child has not started."
	childStatusRule   = "Set an eligible unstarted child to todo in Dispatch: dispatch issue-update --issue <KEY> --status todo. " +
		"Only a person or the project's controller can park, resume a paused child, or close it by hand: ask the controller with escalate."
	childStatusWords      = statusNotTakenYet + " " + childStatusRule
	heldParentRetroStarts = "Legion starts its merger and its retro together, or its retro alone on a run that started before this release, " +
		"by itself once nothing holds it any longer: no issue beneath it is still in the workflow and not in verifying, " +
		"no root that rests on its approval is still in the workflow, and no Dispatch child of it is open."
	heldBeforeRetro   = "its retro"
	heldBeforeMerge   = "its merge and its retro"
	otherProjectChild = "A child of another project runs in that project. Ask its own architect, controller or a person to act on it."
	childrenLeave     = otherProjectChild + " " + childStatusRule
	waitingOnChildren = "WAITING_ON_CHILDREN"
)

func retroHoldTexts(code string) (holding, retro string, childRules bool) {
	switch code {
	case signOffChildInWorkflow:
		return "these issues beneath it are still in the workflow",
			"A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each child to completion.", true
	case signOffRestingRoot:
		return "these roots that rest on its approval are still in the workflow",
			"The design-gate step of each rests on an approval of %[1]s, so %[1]s is accepted after them. Each is a tree of its own: its own architect, or a person, moves it.", false
	}
	return "these Dispatch children of it are open",
		"A parent is accepted after its children, including those that run in another tree. " + otherProjectChild, true
}

// retroHeldWords is the engine's retroHeldNotice (workflow/retro_hold.go:56-68): the move that
// entered the hold, the pass of the task's last step or, where movedBack, a move back out of
// merging; what the hold holds the parent before, the issues of the hold, what to do about them,
// and what starts the retro.
func retroHeldWords(parent string, hold retroHold, movedBack bool) string {
	holding, retro, childRules := retroHoldTexts(hold.code)
	entered := "%[1]s passed its last step"
	if movedBack {
		entered = "%[1]s moved back from merging"
	}
	words := fmt.Sprintf(entered+", and Legion holds it before %[4]s while %[2]s. "+retro+" %[3]s",
		parent, holding+": "+hold.names, heldParentRetroStarts, hold.before)
	if childRules {
		words += " " + childStatusWords
	}
	return words
}

// restingNames names each root by its steps that rest and its phase. The record lists a root by the
// steps that rest on the issue, so it names at least one; a root that names none still holds the
// retro, as any root holds the sign-off, and is named by its phase alone.
func restingNames(roots []RestingRoot) string {
	names := make([]string, len(roots))
	for i, root := range roots {
		names[i] = fmt.Sprintf("%s (in %s)", root.Key, root.Phase)
		if steps := stepsPhrase(root.Steps); steps != "" {
			names[i] = fmt.Sprintf("%s (its %s, in %s)", root.Key, steps, root.Phase)
		}
	}
	return strings.Join(names, ", ")
}

// stepsPhrase names steps as a sentence does, "spec step" or "criteria and spec steps"; "" for none.
func stepsPhrase(steps []string) string {
	switch len(steps) {
	case 0:
		return ""
	case 1:
		return steps[0] + " step"
	}
	return strings.Join(steps[:len(steps)-1], ", ") + " and " + steps[len(steps)-1] + " steps"
}

func openChildNames(open []OpenChild) string {
	named := make([]string, len(open))
	for i, child := range open {
		named[i] = fmt.Sprintf("%s (%s)", child.Key, child.Status)
	}
	return strings.Join(named, ", ")
}

func childCycleSentences(open []OpenChild) string {
	var sentences strings.Builder
	for _, child := range open {
		if child.Cycle != "" {
			fmt.Fprintf(&sentences, " %s is blocked_by %s, which stands above it on its own Dispatch parent chain, so neither can start until a person takes that link off.",
				child.Key, child.Cycle)
		}
	}
	return sentences.String()
}

// heldCause is what the start a wait holds was for: the reason of the notice the move would have
// told of the step it ended (replaced: a move back's "moved back to … by the …: …"), as main's
// engine read it first (awaiting_children.go heldCause, replaced.Reason); else the review that
// moved the task, or else the completion of the step it left.
func heldCause(from Phase, ended string, movedBack bool, replaced string) string {
	switch {
	case replaced != "":
		return replaced
	case from == Reviewing && movedBack:
		return "a review asked for changes"
	case from == Reviewing:
		return "a review approved the head"
	}
	return fmt.Sprintf("the %s completed %s", ended, from)
}

func childrenWaitReason(parent, cause string, open []OpenChild) string {
	return fmt.Sprintf("%s, while these Dispatch children of %s were open: %s", cause, parent, openChildNames(open))
}

// startNamed names the start at place by its phase, and at step, which every role the deployment
// defines runs as, by its role.
func startNamed(t Task, place int64) string {
	step := t.Line[place-1]
	if step.Phase == StepPhase && step.Role != "" {
		return fmt.Sprintf("the %s's step", step.Role)
	}
	return string(step.Phase)
}

func awaitingChildrenWords(parent string, t Task, cause string, open []OpenChild) string {
	words := fmt.Sprintf("%s is in awaiting_children, holding the start of %s: %s. No phase of %s starts while Dispatch shows an open child under it: %s.",
		parent, startNamed(t, t.At), cause, parent, openChildNames(open)) + childCycleSentences(open)
	back := ""
	if place := childrenReturnPlace(t); place != t.At {
		back = fmt.Sprintf(", as %s unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)", startNamed(t, place))
	}
	return words + fmt.Sprintf(" The wait ends when no child under %[1]s is open."+
		" Then %[1]s goes back to the start it held by itself%[4]s, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of %[1]s runs on its head merged with the tip of the pull request's base branch."+
		" It holds no admission slot while it waits, and request_backward_move, sign_off and stop_task on it are refused (%[2]s)."+
		" %[3]s",
		parent, waitingOnChildren, childrenLeave, back)
}
