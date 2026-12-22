package workflow

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/childwait"
)

const (
	statusNotTakenYet = "Read the child in Dispatch for its status, and its Legion record (read_record) for why a todo child has not started."
	childStatusRule   = "From the managing architect's proven Dispatch session, set a child to backlog to park it or todo to start or resume it: " +
		"dispatch issue-update --issue <KEY> --status <status>. " +
		"To end a child, ask its own architect to cancel its tasks under R16. Dispatch closes it when its tasks are done or cancelled and its checks pass."
	childStatusWords  = statusNotTakenYet + " " + childStatusRule
	otherProjectChild = "A child of another project runs in that project. Ask its own architect, controller or a person to act on it."
	childrenLeave     = otherProjectChild + " " + childStatusRule
	waitingOnChildren = "WAITING_ON_CHILDREN"
)

func openChildNames(open []OpenChild) string {
	named := make([]string, len(open))
	for i, child := range open {
		named[i] = child.Key
		if child.Status != "" {
			named[i] += " (" + child.Status + ")"
		}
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
	if childwait.TerminalPhase(string(t.Line[t.At-1].Phase)) {
		return fmt.Sprintf("%s is in awaiting_children, holding the start of %s: %s. The default task waits for this included work: %s. It starts there once the work finishes. ",
			parent, startNamed(t, t.At), cause, openChildNames(open)) + childrenLeave
	}
	words := fmt.Sprintf("%s is in awaiting_children, holding the start of %s: %s. The default task waits for these open children: %s.",
		parent, startNamed(t, t.At), cause, openChildNames(open)) + childCycleSentences(open)
	back := ""
	if place := childrenReturnPlace(t); place != t.At {
		back = fmt.Sprintf(", as %s unless its pull request merged meanwhile (a merge into another issue's branch is no merge of it)", startNamed(t, place))
	}
	return words + fmt.Sprintf(" The wait ends when no child under %[1]s is open."+
		" Then %[1]s goes back to the start it held by itself%[4]s, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of %[1]s runs on its head merged with the tip of the pull request's base branch."+
		" It holds no admission slot while it waits. Legion refuses request_backward_move, sign_off and stop_task (%[2]s)."+
		" %[3]s",
		parent, waitingOnChildren, childrenLeave, back)
}
