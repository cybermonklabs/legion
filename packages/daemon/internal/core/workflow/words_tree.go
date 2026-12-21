package workflow

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/childwait"
)

// The words the architect's texts over children carry, which record.StatusNotTakenYet,
// record.EndChildRule and intake.HeldParentRetroStarts hold for the daemon's other texts.
const (
	statusNotTakenYet = "A status that you wrote and that the daemon has not taken yet does not count until read_record shows it."
	endChildRule      = "End a child with your own status write in Dispatch. " +
		"Write done with a reason when the child's work is done, folded into another issue or no longer needed: " +
		"dispatch issue-update --issue <KEY> --status done --reason '<why>'. " +
		"For a fold, name the carrier in the reason: the issue that carries the work. " +
		"Before the done of a fold, move each issue that is blocked_by the child onto the carrier: " +
		"dispatch issue blocker add --issue <dependent> --blocked-by <carrier> first, then dispatch issue blocker remove --issue <dependent> --blocked-by <child>. " +
		"Done starts those issues, and the Referenced by list of dispatch read names each of them as blocks, or as blocked_by in an older dispatch. " +
		"Before done on a running child, have its worker push the work that the carrier needs. " +
		"Done stops workers the close does not keep. " +
		"It keeps the agent and session of a retro it starts or finds open. " +
		"A merged child's production-check worker is also kept. " +
		"The pod stays while an agent it keeps still needs it. " +
		"A move out of the workflow keeps the running turn of any agent it keeps. " +
		"The daemon tells a kept phase turn that its phase work stops. " +
		"For a retro's agent, the notice also says the retro follows. " +
		"Unless the work of the child's open pull request should land, close that pull request with your own App (gh pr close). " +
		"When it is in the merge queue, first take it out (GraphQL dequeuePullRequest). " +
		"Do this before done, or at once after a done that you wrote first. " +
		"Write backlog or icebox only when a person asked for that move, or as the first step of a restart. " +
		"A restart is backlog, then rerun_child. " +
		"Say why in a dispatch comment. " +
		"Write no status on a child that is already done, because a move out of done ends an open production check. " +
		"After each move, read the child back (dispatch read --issue <KEY>). " +
		"When the daemon set the move back, write it again."
	endChildWords     = statusNotTakenYet + " " + endChildRule
	otherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
		"once it has the legion label, and its own architect or a person moves it."
	childrenLeave     = otherProjectChild + " A child you released and a child you did not release leave by the same status write. " + endChildRule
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
	return words + fmt.Sprintf(" The wait ends when no child under %[1]s is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %[1]s to an issue outside its tree or to no parent."+
		" Then %[1]s goes back to the start it held by itself%[4]s, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of %[1]s runs on its head merged with the tip of the pull request's base branch."+
		" It holds no admission slot while it waits. Legion refuses request_backward_move and sign_off (%[2]s). The owner can use stop_task to discard the saved default start."+
		" %[3]s",
		parent, waitingOnChildren, childrenLeave, back)
}
