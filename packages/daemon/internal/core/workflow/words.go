package workflow

import (
	"fmt"
	"strings"
)

// The scale of a retro's rating of the plan, as steprecord.RatingLeast and RatingMost hold it.
const (
	RatingLeast = 1
	RatingMost  = 5
)

// StaleEntryInstruction is what a HANDOFF_STALE_ENTRY refusal tells the worker after the clause that
// names the entries: the one text the plugins' STALE_ENTRY_INSTRUCTION holds.
const StaleEntryInstruction = "End this turn without completing. The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt. That task is work of its own: do what it asks at the head it names and complete it with a report of its own, never this completion's report, commit or verdict"

func retryChangedWords(issue string) string {
	return fmt.Sprintf("the same completion of %s was sent again with another report: the daemon holds the first call's report under this completion's key, and a retry sends that report again; nothing was recorded", issue)
}

func writeFailedWords(issue string) string {
	return fmt.Sprintf("Dispatch did not take the handoff record of this completion of %s; send the same completion again; nothing was recorded", issue)
}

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

func notTheStepsWorkerWords(claim, role, issue, worker string) string {
	return fmt.Sprintf("%s is a claim of the %s of %s, and %s works its step: only that claim's completion reports the step; this completion changed nothing", claim, role, issue, worker)
}

func notCurrentPhaseWords(role string, p Phase, issue string) string {
	return fmt.Sprintf("the %s does not run phase %s of %s; this completion changed nothing", role, p, issue)
}

func unraisedEntryWords(issue, role string, p Phase, current, serving int64) string {
	return fmt.Sprintf("this completion is of entry %d of phase %s of %s, and the %s's phases row is on entry %d: the daemon raises that entry in the transaction that composes the entry's task, so no task it hands out carries an entry above it. Nothing was recorded; end this turn without completing and tell the architect",
		serving, p, issue, role, current)
}

func staleEntryWords(issue, role string, p Phase, current, serving int64, clause string) string {
	return fmt.Sprintf("%s handed the %s phase %s again: this completion is of entry %d, which is %d behind the entry %d the phase is on, and %s; nothing was recorded. ",
		issue, role, p, serving, current-serving, current, clause) + StaleEntryInstruction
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

func returnNoPlanWords(n int64, issue string) string {
	return fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send the fail again without returnTo; this report moved nothing",
		n, issue)
}

func returnNoStepWords(n int64, task, issue string, reported Phase, roles string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing",
		n, task, issue, reported, roles)
}

func returnPastWords(n int64, task, issue string, steps int64, sent string) string {
	return fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose %s failed; send the fail again naming an earlier step of that task, or without returnTo; this report moved nothing",
		n, task, issue, steps, sent)
}

func returnNotBeforeWords(n int64, role, task, issue, sent string) string {
	return fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before %s, the step that failed; send the fail again naming an earlier step, or without returnTo; this report moved nothing",
		n, n, role, task, issue, sent)
}

const failedTasksUnexpectedWords = "this completion attests no current inputs; nothing was recorded"

func reportRequiredWords(role string, reported Phase, issue, word string) string {
	return fmt.Sprintf("the %s's completion of phase %s of %s carries no report, and the completion of that phase carries its %s handoff report as one JSON object in report; nothing was recorded",
		role, reported, issue, word)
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

// noInputDefectWords is the defect a failure of step place (role) of task records where the step
// attests no task (defectOf): summary is the failure's.
func noInputDefectWords(issue, task string, place int64, role, summary string) string {
	return fmt.Sprintf("step %d (%s) of task %s of %s failed: %s. The step attests no task, so no return takes its work back.",
		place, role, task, issue, summary)
}

// doneInputsDefectWords is the defect a failure of step place (role) of task records where each task
// it failed is on main, done and merged on its own (defectOf): summary is the failure's.
func doneInputsDefectWords(issue, task string, place int64, role, summary string, failed []string) string {
	return fmt.Sprintf("step %d (%s) of task %s of %s failed %s: %s. Each of them is done and merged on its own, so no return takes its work back.",
		place, role, task, issue, strings.Join(failed, ", "), summary)
}

// headFailedChecksWords names the failing and cancelled checks of a head_failed, each list only
// where it holds a check.
func headFailedChecksWords(failing, cancelled []string) string {
	var words string
	if len(failing) > 0 {
		words += "; failing: " + strings.Join(failing, ", ")
	}
	if len(cancelled) > 0 {
		words += "; cancelled: " + strings.Join(cancelled, ", ")
	}
	return words
}

// headFailedWords is why hf, a head_failed of task, moves its work back (headFailed), naming the
// failing and cancelled checks (R7a), which the returned start carries as its reason.
func headFailedWords(issue, task string, hf HeadFailed) string {
	var words string
	if hf.Kind == HeadFailedMerge {
		words = fmt.Sprintf("the merge of task %s of %s failed at head %s", task, issue, hf.Head)
	} else {
		words = fmt.Sprintf("a CI check failed at head %s of task %s of %s", hf.Head, task, issue)
	}
	return words + headFailedChecksWords(hf.Failing, hf.Cancelled)
}

// headFailedDefectWords is the defect a head_failed records where every task the failed task reads
// is on main (headFailed), which its cancel carries as the reason too.
func headFailedDefectWords(issue, task string, hf HeadFailed) string {
	return headFailedWords(issue, task, hf) + ", and the work of each task it reads is on main, so no return takes it back."
}

// headFailedMoreWords is what the worker of a fix already under way is told where a later
// settlement of the same head of task names checks that newly fail (repeatHeadFailed).
func headFailedMoreWords(issue, task, head string, newly []string) string {
	return fmt.Sprintf("more checks fail at head %s of task %s of %s: %s", head, task, issue, strings.Join(newly, ", "))
}

// rerunFreshWords is why a step that ran again count times in a row starts a fresh agent (design
// row 4 of INFRA-3570), which the rerun-fresh notice tells the owner, and the rerun-controller
// notice the controller where the owner works the step.
func rerunFreshWords(issue, task string, place int64, role string, count int64) string {
	return fmt.Sprintf("step %d (%s) of task %s of %s ran again %d times in a row, so it starts a fresh agent.",
		place, role, task, issue, count)
}

// rerunControllerWords is what the controller is told of a step that keeps running again: twice the
// limit of runs again in a row.
func rerunControllerWords(issue, task string, place int64, role string, count int64) string {
	return fmt.Sprintf("step %d (%s) of task %s of %s ran again %d times in a row and still fails.",
		place, role, task, issue, count)
}
