package workflow

import "fmt"

// The codes of the sign-off's refusals of its task (the engine's actScope and signOff), and of
// its task's wait for the join of its needs (signOffJudged).
const (
	taskNotAtPhase          = "TASK_NOT_AT_PHASE"
	taskRequired            = "TASK_REQUIRED"
	signOffOutsideAccepting = "SIGNOFF_OUTSIDE_ACCEPTING"
	signOffJoinWaiting      = "SIGNOFF_JOIN_WAITING"
)

const ownTreeChildMover = "A child that runs as a tree of its own is moved by its own architect or a person."

// endChildrenFirst is the engine's endChildrenFirst: the rules for ending a child, then what to do
// while none can finish, holding hold.
func endChildrenFirst(hold string) string {
	return endChildWords + " When a child can neither finish nor take one of these moves, ask the person. Hold the " + hold + " until they answer."
}

// heldAcceptanceBack is the words of the start a held acceptance of t goes back to once no child
// under it is open: the first step after the implementer's, where that is not the acceptance.
func heldAcceptanceBack(t Task) string {
	if back, _ := stepAt(t, childrenReturnPlace(t)); back.Phase != Accepting {
		return ", a held acceptance as " + string(back.Phase)
	}
	return ""
}

// signOffHoldWords is the sign-off's refusal of the hold code, naming names, back the words of
// heldAcceptanceBack.
func signOffHoldWords(code, issue, names, back string) string {
	switch code {
	case signOffChildInWorkflow:
		return fmt.Sprintf("%[1]s is not accepted while these issues beneath it are still in the workflow: %[2]s. A parent is accepted only once no issue beneath it is still in the workflow and not in verifying, on a head that need not carry its children's merges, once each check a role runs has a pass at that head whose observed line names a base commit that carries every needed child's merge. Run each one to done: unless the pull request of %[1]s has merged, the next admission pass moves it to awaiting_children, and once no child under it is open it goes back by itself to the start it held%[3]s; otherwise sign off again. ",
			issue, names, back) + endChildrenFirst("acceptance")
	case signOffRestingRoot:
		return fmt.Sprintf("%[1]s is not accepted while these roots that rest on its approval are still in the workflow: %[2]s. The design-gate step of each rests on an approval of %[1]s, so %[1]s is accepted after them. Each is a tree of its own: its own architect, or a person, moves it. Sign off again once each one is done or out of the workflow",
			issue, names)
	}
	return fmt.Sprintf("%[1]s is not accepted while these Dispatch children of it are open: %[2]s. A parent is accepted after its children, a child that runs as a tree of its own included: run each one to done, releasing one that was never released. ",
		issue, names) + otherProjectChild +
		fmt.Sprintf(" Unless the pull request of %[1]s has merged, the next admission pass moves it to awaiting_children, and once no child under it is open it goes back by itself to the start it held%[2]s; otherwise sign off again. ", issue, back) +
		ownTreeChildMover + " " + endChildrenFirst("acceptance")
}

// signOffJoinWaitingWords is the sign-off's SIGNOFF_JOIN_WAITING refusal of task, which stands at
// its acceptance while its step waits for the join of its needs (the words of signoff-joined-head's
// engine refusal, cybermonklabs/legion#11136).
func signOffJoinWaitingWords(task, issue string) string {
	return fmt.Sprintf("task %s of %s stands at accepting, and the task waits for the join of its needs; sign it off once that join lands; this sign-off changed nothing",
		task, issue)
}

// signOffWaitingWords is the sign-off's WAITING_ON_CHILDREN refusal to the architect, t the task
// whose start the wait holds (the engine's waitingRefusal).
func signOffWaitingWords(issue string, t Task, open []OpenChild) string {
	if len(open) == 0 {
		return fmt.Sprintf("%s waits in awaiting_children, holding the start of %s, and no Dispatch child of it is open now: at the next admission pass it %s. It stands in no phase that sign_off acts on, so this sign_off changed nothing",
			issue, startNamed(t, t.At), goesBackWords(t))
	}
	return fmt.Sprintf("%[1]s waits in awaiting_children on these open Dispatch children of it: %[2]s. It stands in no phase that sign_off acts on, so this sign_off changed nothing; once no child under it is open, %[1]s %[3]s. Act on the children: release one that should run, or move one out from under %[1]s to an issue outside its tree or to no parent. ",
		issue, openChildNames(open), goesBackWords(t)) + otherProjectChild + " " + endChildWords
}

// signOffOutsideWords is the engine's SIGNOFF_OUTSIDE_ACCEPTING words, naming the issue's standing.
func signOffOutsideWords(issue string, p Phase) string {
	return fmt.Sprintf("%s is in phase %s, not accepting; this sign-off changed nothing", issue, p)
}
