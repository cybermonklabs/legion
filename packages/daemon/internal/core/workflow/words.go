package workflow

import "fmt"

// The scale of a retro's rating of the plan, as steprecord.RatingLeast and RatingMost hold it.
const (
	RatingLeast = 1
	RatingMost  = 5
)

// StaleEntryInstruction is what a HANDOFF_STALE_ENTRY refusal tells the worker after the clause that
// names the entries: the one text the plugins' STALE_ENTRY_INSTRUCTION holds.
const StaleEntryInstruction = "End this turn without completing. The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt. That task is work of its own: do what it asks at the head it names and complete it with a report of its own, never this completion's report, commit or verdict"

// RunSupersededInstruction is what a HANDOFF_RUN_SUPERSEDED refusal tells the worker after the
// clause that names the entries: the one text the plugins' RUN_SUPERSEDED_INSTRUCTION holds.
const RunSupersededInstruction = "end this turn without completing and tell the architect"

// NotCurrentStepInstruction is what a HANDOFF_NOT_CURRENT_STEP refusal tells the worker after the
// clause that names the step its task stands at: the one text the plugins'
// NOT_CURRENT_STEP_INSTRUCTION holds.
const NotCurrentStepInstruction = "end this turn without completing; the daemon sends you any next task itself"

func staleGenerationWords(issue string, generation, reported int64) string {
	return fmt.Sprintf("%s is on generation %d and this completion is generation %d's; the run it reports is over", issue, generation, reported)
}

func signOffWords(issue string) string {
	return fmt.Sprintf("the architect accepts %s with sign_off, not handoff_complete; this completion changed nothing", issue)
}

func noStepOfPlanWords(role, issue string) string {
	return fmt.Sprintf("the %s's agent runs no step of any task of the plan of %s, so the completion completes no phase; this completion changed nothing", role, issue)
}

func passedWords(task, issue string) string {
	return fmt.Sprintf("Task %s of %s passed its own steps and waits for attestation. This completion changed nothing.", task, issue)
}

// lateMemberRefusedWords is the refusal of the report of a step of a group of joined steps sent after
// its group decided (lateMember): the report serves no run, since its group's decision ended its
// step's run, and the way on is to end the turn.
func lateMemberRefusedWords(issue, task, role string) string {
	return fmt.Sprintf("the %s's report on task %s of %s serves no run: the steps that run together with it already reported, and their group decided, which ended its step's run; nothing was recorded, and the group's decision stands. End this turn; the daemon sends your next task when there is one",
		role, task, issue)
}

func notTheStepsWorkerWords(claim, role, issue, worker string) string {
	return fmt.Sprintf("%s is a claim of the %s of %s, and %s works its step: only that claim's completion reports the step; this completion changed nothing", claim, role, issue, worker)
}

func notCurrentPhaseWords(role string, p Phase, issue string) string {
	return fmt.Sprintf("the %s does not run phase %s of %s; this completion changed nothing", role, p, issue)
}

// notCurrentStepWords name the place the task stands at, at, of phase stands: its retro or its
// merge by that name, as returnRefusal names them, and any other place as its step.
func notCurrentStepWords(role, task, issue string, at int64, stands Phase) string {
	of := issue
	if task != "" {
		of = fmt.Sprintf("task %s of %s", task, issue)
	}
	place := fmt.Sprintf("step %d", at)
	switch stands {
	case Retro:
		place = "the retro"
	case Merging:
		place = "the merge"
	}
	return fmt.Sprintf("the %s's completion is not of the run of %s of %s, where the task stands; this completion changed nothing: ",
		role, place, of) + NotCurrentStepInstruction
}

func unraisedEntryWords(issue, role string, p Phase, current, serving int64) string {
	return fmt.Sprintf("this completion is of entry %d of phase %s of %s, and the %s's phases row is on entry %d: the daemon raises that entry in the transaction that composes the entry's task, so no task it hands out carries an entry above it. Nothing was recorded; end this turn without completing and tell the architect",
		serving, p, issue, role, current)
}

func staleEntryWords(issue, role string, p Phase, current, serving int64, clause string) string {
	return fmt.Sprintf("%s handed the %s phase %s again: this completion is of entry %d, which is %d behind the entry %d the phase is on, and %s; nothing was recorded. ",
		issue, role, p, serving, current-serving, current, clause) + StaleEntryInstruction
}

func runSupersededWords(issue, role string, p Phase, current, superseding int64) string {
	return fmt.Sprintf("%s owes the %s's step of phase %s a start at entry %d, above the entry %d of the run this completion is read against: that run is superseded, and the start that supersedes it has not run, so this completion reports no step that stands. Nothing was recorded; ",
		issue, role, p, superseding, current) + RunSupersededInstruction
}

// behindClause is "" where a report behind its role's entry is taken, and otherwise what refuses it:
// only a phase that ends with a handoff record names the work it is of, and only a verdict on the
// head the record holds, of an entry no move back raised, answers for the entry that stands.
func behindClause(recordBacked bool, commit, head string, movedBack bool) string {
	if !recordBacked {
		return "this phase ends with no handoff record this role writes, so nothing this completion names says which entry's work it is"
	}
	if !movedBack && commit != "" && commit == head {
		return ""
	}
	gave := "this completion names no commit"
	if commit != "" {
		gave = "this completion is at commit " + commit
	}
	holds := "the record holds no pull request for the issue"
	if head != "" {
		holds = "the pull request the record holds is at head " + head
	}
	clause := gave + " while " + holds
	if movedBack {
		clause += ", and the move that handed the phase out again moved the issue back, which asks for this phase's work to be done again, so no verdict on either head answers for it"
	}
	return clause
}

func lingeringWords(tree, role string, reported Phase, issue string) string {
	return fmt.Sprintf("the tree %s is lingering after it left the workflow, so the %s's completion of phase %s of %s changed nothing", tree, role, reported, issue)
}

// stepWord is the engine's record.PlanStep.Role of step, the word a refusal names it by in
// "step N (word)" (returnStep): the role the plan names it with. The line's role of the owner's
// acceptance is its architect (record.PlaceRole), and the plan names it acceptance, the one role the
// key owner goes with (plan/validate_steps.go:79); every other step's line role is its plan's.
func stepWord(step LineStep) string {
	if step.Owner {
		return "acceptance"
	}
	return step.Role
}

// stepListWord is step's word in a refusal's list of its task's steps (the engine's plan.Words, its
// plan.Step.String, plan/plan.go:58-63): its stepWord, then ":" and its plan key where it has one
// (LineStep.Key, which the loader fills from the plan), so the owner's acceptance is
// "acceptance:owner".
func stepListWord(step LineStep) string {
	if step.Key == "" {
		return stepWord(step)
	}
	return stepWord(step) + ":" + step.Key
}

func returnNoPlanWords(n int64, issue string) string {
	return fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send the fail again without returnTo; this report moved nothing",
		n, issue)
}

func returnNoStepWords(n int64, task, issue string, reported Phase, steps string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing",
		n, task, issue, reported, steps)
}

func returnPastWords(n int64, task, issue string, steps int64, sent string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose %s failed; send the fail again naming an earlier step of that task, or without returnTo; this report moved nothing",
		n, task, issue, steps, sent)
}

func returnNotBeforeWords(n int64, word, task, issue, sent string) string {
	return fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before %s, the step that failed; send the fail again naming an earlier step, or without returnTo; this report moved nothing",
		n, n, word, task, issue, sent)
}

const failedTasksUnexpectedWords = "this completion attests no current inputs; nothing was recorded"

func reportRequiredWords(role string, reported Phase, issue, word string) string {
	return fmt.Sprintf("the %s's completion of phase %s of %s carries no report: phase %s of %s ends with its %s handoff, so the completion carries its %s handoff report as one JSON object in report; nothing was recorded",
		role, reported, issue, reported, issue, word, word)
}

func reportUnexpectedWords(role string, reported Phase, issue string) string {
	return fmt.Sprintf("the %s's completion of phase %s of %s carries a report, and only the completion of a phase that ends with a handoff record, by the role that writes it, carries one; send it again without report; nothing was recorded",
		role, reported, issue)
}

func completionOfWords(reported Phase, issue string) string {
	return fmt.Sprintf("this completion of phase %s of %s", reported, issue)
}

func ratingRequiredWords(what string) string {
	return fmt.Sprintf("%s carries no rating of the plan, and the completion that ends the retro rates it: rate the plan the issue ran from %d (the plan cost the work) to %d (the plan fit the work) in planRating, say why in planReason, and send it again; nothing was recorded",
		what, RatingLeast, RatingMost)
}

func ratingUnexpectedWords(what string) string {
	return fmt.Sprintf("%s names planRating or planReason, and only the completion that ends the retro rates the plan; send it again without both, and nothing was recorded", what)
}

func invalidReturnToWords(returnTo int64) string {
	return fmt.Sprintf("returnTo is %d, and it names a step of the task by its place, 1 for its first; nothing was recorded", returnTo)
}
