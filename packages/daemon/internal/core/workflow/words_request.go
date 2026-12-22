package workflow

import (
	"fmt"
	"strings"
)

// The words of the three requests the workflow core takes: the move back (request_backward_move),
// the retry of a step's worker (legion claims retry) and the scope of an owner's act. Each is the
// engine's sentence, word for word. The Lean copy's RequestWords.lean holds the same words.

// taskNotAtPhaseWords is the engine's intake.TaskNotAtPhase, stands "" for a task the plan does not
// hold.
func taskNotAtPhaseWords(issue, task string, stands, at Phase) string {
	if stands == "" {
		return fmt.Sprintf("the plan of %s holds no task %s, so it stands at no %s.", issue, task, at)
	}
	return fmt.Sprintf("task %s of %s stands at %s, not at %s.", task, issue, stands, at)
}

// taskRequiredWords is the engine's intake.TaskRequired.
func taskRequiredWords(issue string, tasks []string, at Phase) string {
	return fmt.Sprintf("tasks %s of %s each stand at %s: name the task with task.", strings.Join(tasks, ", "), issue, at)
}

// taskOfNoPlanWords is the engine's intake.TaskOfNoPlan.
func taskOfNoPlanWords(issue, task string) string {
	return fmt.Sprintf("%[1]s has no plan of tasks in Legion's record, so it has no task %[2]s; a call that names no task acts on %[1]s itself. This call changed nothing.", issue, task)
}

// describeEntry names a run of a step as the architect's request fence does (the engine's
// BackwardMove.StaleEntry).
func describeEntry(e StepEntry) string {
	if e == (StepEntry{}) {
		return "no run of a step"
	}
	return fmt.Sprintf("run %d of the %s at place %d of task %s", e.Starts, e.Kind, e.Place, e.Task)
}

func backwardStaleGenerationWords(issue string, asked, current int64) string {
	return fmt.Sprintf("the backward move was asked for generation %d of %s, and %s is on generation %d now. Read the issue again before you move it back. This move changed nothing.",
		asked, issue, issue, current)
}

func backwardStaleEntryWords(issue string, asked, current StepEntry) string {
	return fmt.Sprintf("the backward move was asked of %s of %s, and %s stands at %s now. Read the run that stands before you move it back. This move changed nothing.",
		describeEntry(asked), issue, issue, describeEntry(current))
}

// theRoles is roles as a refusal names them, "the implementer and the reviewer", and "" for none.
func theRoles(roles []string) string {
	if len(roles) == 0 {
		return ""
	}
	return "the " + strings.Join(roles, " and the ")
}

func backwardNoToWords(role, issue string) string {
	return fmt.Sprintf("a backward move names the phase it moves to; the %s's move of %s named none, so it changed nothing", role, issue)
}

func backwardJoinedWords(t Task, issue, role string, to Phase) string {
	var steps strings.Builder
	fmt.Fprintf(&steps, "%d (%s)", t.At, t.Line[t.At-1].Role)
	for p := t.At + 1; isStepPlace(t, p) && t.Line[p-1].Together; p++ {
		fmt.Fprintf(&steps, " and %d (%s)", p, t.Line[p-1].Role)
	}
	return fmt.Sprintf("task %s of %s stands at steps %s, which run together: it returns once, after each of them reported, "+
		"to the earliest step their reports name, so a step of them sends the work back with its own report and not with a move. "+
		"A tester's fail names that step with returnTo, and a report that names none returns the work to the implementation step before them. "+
		"The %s's move to %s changed nothing.", t.ID, issue, steps.String(), role, to)
}

func backwardTwoWords(task, issue string, p1 int64, r1 string, p2 int64, r2 string, at Phase, roles string) string {
	return fmt.Sprintf("task %s of %s has more than one earlier step that runs as step; the two nearest are %d (%s) and %d (%s), ", task, issue, p1, r1, p2, r2) +
		fmt.Sprintf("so a move back to step does not say which one the task returns to; this move changed nothing. A move back from %s names ", at) +
		fmt.Sprintf("the place with request_backward_move and returnTo, sent by %s.", roles)
}

func backwardUnservedWords(at, to Phase, role, issue string) string {
	return fmt.Sprintf("a backward move reaches an earlier step of the task, at an earlier phase or at step, and no backward row of %s serves %s; the %s's move of %s changed nothing",
		at, to, role, issue)
}

func backwardNotTheRoleWords(at Phase, issue, owners, role string, to Phase) string {
	return fmt.Sprintf("a backward move is the role running the issue's phase: %s of %s is %s, so the %s's move to %s changed nothing", at, issue, owners, role, to)
}

func backwardAtNoActWords(n int64, task, issue string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s stands at no act, not at a step; send the move again without returnTo; nothing was recorded", n, task, issue)
}

func backwardReturnNoPlanWords(n int64, issue string) string {
	return fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send the move again without returnTo; nothing was recorded", n, issue)
}

func backwardReturnNoStepWords(n int64, task, issue string, at Phase, steps string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so this move names no step of the task to return to; send the move again without returnTo; nothing was recorded",
		n, task, issue, at, steps)
}

func backwardReturnPastWords(n int64, task, issue string, steps int64, sent string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose %s moves back; send the move again naming an earlier step of that task, or without returnTo; nothing was recorded",
		n, task, issue, steps, sent)
}

func backwardReturnNotBeforeWords(n int64, role, task, issue, sent string) string {
	return fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before %s, the step that moves back; send the move again naming an earlier step, or without returnTo; nothing was recorded",
		n, n, role, task, issue, sent)
}

func backwardReturnPhaseWords(n, p int64, role, task string, runs, to Phase) string {
	return fmt.Sprintf("returnTo %d names step %d (%s) of task %s, which runs as %s, and to names %s; this move changed nothing.", n, p, role, task, runs, to)
}

func backwardMergedWords(role, issue string, to Phase) string {
	return fmt.Sprintf("the %s's move of %s to %s changed nothing: its pull request has merged; a merged change never moves back", role, issue, to)
}

func backwardLingeringWords(tree, role string, to Phase, issue string) string {
	return fmt.Sprintf("the tree %s is lingering after it left the workflow, so the %s's backward move to %s of %s changed nothing", tree, role, to, issue)
}

func backwardStaleWords(issue, role string, at Phase, current, served int64) string {
	return fmt.Sprintf("%s handed the %s phase %s again: this move back is of entry %d, which is %d behind the entry %d the phase is on, so it changed nothing. ",
		issue, role, at, served, current-served, current) +
		"End this turn without moving the issue. The task of the entry the phase is on is owed to this claim, and the daemon sends it by itself: " +
		"judge that task's work at the head it names, and move the issue back in its turn if that work calls for it"
}

func backwardNotTheWorkerWords(by, role, issue, worker string) string {
	return fmt.Sprintf("%s is a claim of the %s of %s, and %s works its step: only that claim's move sends the step back; this move changed nothing", by, role, issue, worker)
}

// BackwardMoveReason is the move back as the issue shows it, posted on the issue: the phase it left,
// the one it went to, the role that asked and that role's own words, or that it gave none. The route
// measures it against Dispatch's bounds and refuses a reason past them before the fact (api's
// phaseBackward).
func BackwardMoveReason(from, to Phase, role, reason string) string {
	asked := fmt.Sprintf("Legion moved this issue from %s back to %s at the %s's request", from, to, role)
	switch {
	case reason == "":
		return asked + ", which gave no reason."
	case strings.HasSuffix(reason, ".") || strings.HasSuffix(reason, "!") || strings.HasSuffix(reason, "?"):
		return asked + ": " + reason
	}
	return asked + ": " + reason + "."
}

// backwardNoticeWords is what the move back's phase-finished notice tells the owner.
func backwardNoticeWords(to Phase, ended, reason string) string {
	return fmt.Sprintf("moved back to %s by the %s: %s", to, ended, reason)
}

const requestBackwardMove = "request_backward_move"

// goesBackWords is where the return out of awaiting_children takes the start t holds (the engine's
// goesBack).
func goesBackWords(t Task) string {
	if back := childrenReturnPlace(t); back != t.At {
		return fmt.Sprintf("goes back to %s by itself, or to %s, the start it holds, if its pull request merged during the wait (a merge into another issue's branch is no merge of it)",
			startNamed(t, back), startNamed(t, t.At))
	}
	return fmt.Sprintf("goes back to %s, the start it holds, by itself", startNamed(t, t.At))
}

// waitingRefusalWords is the engine's waitingRefusal of a move back of requester while t waits in
// awaiting_children.
func waitingRefusalWords(s State, t Task, requester string) string {
	if len(s.OpenChildren) == 0 {
		return fmt.Sprintf("%s waits in awaiting_children, holding the start of %s, and no Dispatch child of it is open now: at the next admission pass it %s. ",
			s.Issue, startNamed(t, t.At), goesBackWords(t)) +
			fmt.Sprintf("It stands in no phase that %s acts on, so this %s changed nothing", requestBackwardMove, requestBackwardMove)
	}
	ending := fmt.Sprintf("The architect of %s acts on its children; tell it what you found.", s.Issue)
	if requester == Architect {
		ending = fmt.Sprintf("Act on the children: release one that should run, or move one out from under %s to an issue outside its tree or to no parent. %s %s",
			s.Issue, otherProjectChild, endChildWords)
	}
	return fmt.Sprintf("%s waits in awaiting_children on these open Dispatch children of it: %s. ", s.Issue, openChildNames(s.OpenChildren)) +
		fmt.Sprintf("It stands in no phase that %s acts on, so this %s changed nothing; once no child under it is open, %s %s. %s",
			requestBackwardMove, requestBackwardMove, s.Issue, goesBackWords(t), ending)
}

func phaseNotRestartedWords(role, issue string, p Phase) string {
	return fmt.Sprintf("the %s does not work %s's phase %s, so nothing restarted it", role, issue, p)
}

// restartsStoppedWords is the architect's notice that the core owes o's entry no more: the sessions
// of o's claim at that run of the step ended at least limit times (workerLostJudge).
// The architect escalates to request a controller retry once the cause is fixed.
func restartsStoppedWords(issue string, o Owe, limit int64) string {
	return fmt.Sprintf("the %s's session of task %s of %s, the claim %s at run %d of the step at place %d, ended at least %d times, "+
		"so the workflow starts it no more. Find what ends it, then escalate (the legion tool's escalate) to ask the controller "+
		"to retry the claim %s (legion claims retry) once that is fixed.", o.Role, o.Task, issue, o.Claim, o.Entry, o.Place, limit, o.Claim)
}

func stepMovedWords(role, issue, now, asked string) string {
	return fmt.Sprintf("the %s's step of %s is the claim %s's now, not %s's, so nothing restarted it", role, issue, now, asked)
}

func restartLingeringWords(tree, role, issue string) string {
	return fmt.Sprintf("the tree %s is lingering after it left the workflow, so the operator's restart of the %s of %s changed nothing", tree, role, issue)
}

// retryHeldParentWords is why a parent held before its retro is not retried, by the first hold on its
// acceptance, or, where none holds it, by its tree (the engine's intake.RetryOfHeldParent and
// RetryOfHeldParentUntilTreeRuns).
func retryHeldParentWords(s State, t Task) string {
	hold, holds := retroHoldOf(s, t)
	before, _ := heldBefore(t)
	if holds {
		holding, _, _ := retroHoldTexts(hold.code)
		return fmt.Sprintf("%s waits before %s while %s. %s This retry changed nothing.", s.Issue, before, holding+": "+hold.names, heldParentRetroStarts)
	}
	waits := fmt.Sprintf("its tree %s waits in the line to be opened, and Legion starts %s once the tree runs", s.Tree, before)
	if s.Lingers {
		waits = fmt.Sprintf("its tree %s lingers after its root left the workflow, and Legion starts %s once the tree runs again", s.Tree, before)
	}
	return fmt.Sprintf("%s waits before %s, and no issue holds it any longer: %s. This retry changed nothing.", s.Issue, before, waits)
}
