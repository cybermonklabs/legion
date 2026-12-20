package workflow

import "fmt"

const (
	noInputsWords            = "this step attests no implementation inputs. Nothing was recorded."
	passNamesFailedWords     = "a passing report cannot name failedTasks. Nothing was recorded."
	failedNeedRejectionWords = "an approval cannot report failed implementation inputs; nothing was recorded"
	attestationWaitingWords  = "This step waits for its inputs or its gate. Nothing was recorded."
	inputRunningWords        = "An implementation input has not passed at a recorded head. Nothing was recorded."
	staleReadWords           = "the ancestry read belongs to another entry, attempt or source head; nothing was recorded"
	rejoinReason             = "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."
)

func failedTaskInvalidWords(id, task string) string {
	return fmt.Sprintf("failedTasks names %q, which is not a distinct implementation input of task %s. Nothing was recorded.", id, task)
}

func failedTasksRequiredWords(task string, inputs []string) string {
	return fmt.Sprintf("task %s reads implementation tasks %v; its failure must identify every failed input with failedTasks. Nothing was recorded.", task, inputs)
}

func oldHeadWords(head, task, source string) string {
	return fmt.Sprintf("read head %s has no proof that it contains task %s at %s; nothing was recorded", head, task, source)
}

// mergedDefectWords is the text of the defect recordMergedDefects records where step place (role) of
// task failed failed, whose work is already on main: it names that task and holds the step's report,
// its record and summary.
func mergedDefectWords(issue, task string, place int64, role, failed, summary, record string, noRun bool) string {
	source := "record " + record
	if noRun {
		source += ", no run of the step was open"
	}
	return fmt.Sprintf("Step %d (%s) of task %s of %s failed task %s, whose work is already on main, so no return can take it back. Its report (%s): %s",
		place, role, task, issue, failed, source, summary)
}

// ownRequestOnMainWords is the words told the reviewer of task, whose own work is already on main,
// where a review of the pull request pull at head requested changes: the request on GitHub decides
// nothing, and the verdict of the step's completion does (INFRA-3570 spec v135, "A review round").
func ownRequestOnMainWords(pull, head, task string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step. Task %s's own work is already on main, "+
		"and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. "+
		"A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back.", pull, head, task, task)
}

// inputsRequestOnMainWords is the words told the reviewer of task where a review of the pull request
// pull at head requested changes and every task the request fails, failed, is already on main: no
// return can take that work back, and the verdict of the step's completion decides what it records
// (verdictOf reads it where GitHub does not decide). A fail that names no task fails the step's one
// input, so the reviewer names the tasks it fails only where the step attests more than one.
func inputsRequestOnMainWords(pull, head, task string, failed []string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task the request fails, %v, is already on main, so no return can take that work back. Nothing was sent back. "+
		"Complete this step with your verdict: a pass records nothing, and a fail records a defect of the issue for each task it fails, which the issue's next change carries; "+
		"name the tasks it fails where the step attests more than one.", pull, head, task, failed)
}

// failStandsOnMainWords is the words told the agent of task's step at head once its fail stands
// because every task it fails, failed, is already on main (recordMergedDefects): task's own work
// where it fails task alone, else the work of the tasks it fails.
func failStandsOnMainWords(task, head string, failed []string) string {
	if len(failed) == 1 && failed[0] == task {
		return fmt.Sprintf("The fail of task %s's step at head %s stands, and task %s's own work is already on main, so no return can take that work back. "+
			"Legion recorded a defect of the issue for it, which the issue's next change carries.", task, head, task)
	}
	return fmt.Sprintf("The fail of task %s's step at head %s stands, and the work of the tasks it fails, %v, is already on main, so no return can take that work back. "+
		"Legion recorded a defect of the issue for each, which the issue's next change carries.", task, head, failed)
}

// linkedUndecidedWords is the words told the reviewer of task where a review of the linked pull
// request pull at head requested changes and task's own pull request holds no decision of the round,
// so the request names no task.
func linkedUndecidedWords(pull, head, task string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and task %s's own pull request holds no review decision of this round, so the request names no task that step fails. Nothing was recorded. "+
		"Review task %s's own pull request: approve it, or request changes there and name the tasks that fail.", pull, head, task, task, task)
}

// closedPullRequestWords is the words of the refusal of task's completion on a pull request closed
// without merging, pr the closed pull request as the state holds it: the route's words, with the
// reason.
func closedPullRequestWords(task string, pr PullRequest) string {
	return fmt.Sprintf("pull request %s of task %s is closed without merging, so this completion cannot move the task; nothing was recorded. "+
		"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again.",
		prName(pr.Repo, pr.Number), task)
}

// mergedAtAnotherHeadWords is the words of the refusal of task's completion at commit on a pull
// request merged at another head, pr the merged pull request as the state holds it: they name the
// merged head.
func mergedAtAnotherHeadWords(task, commit string, pr PullRequest) string {
	return fmt.Sprintf("pull request %s of task %s is merged at head %s, not at this completion's commit %s, so this completion cannot move the task; nothing was recorded. "+
		"If %s holds your work, complete again with a report whose head is %s; otherwise your architect decides this issue's phase.",
		prName(pr.Repo, pr.Number), task, pr.Head, commit, pr.Head, pr.Head)
}

// settledPullRequestWords is the words of implementsOnSettledPullRequest's refusal of task's
// completion at commit.
func settledPullRequestWords(task, commit string, pr PullRequest) string {
	if pr.State == PullRequestClosed {
		return closedPullRequestWords(task, pr)
	}
	return mergedAtAnotherHeadWords(task, commit, pr)
}

func inputHeadWords(input, issue, verdict, head, source, task string) string {
	return fmt.Sprintf("Task %s of %s %s attestation at head %s (implementation head %s). Task %s needs its work. "+
		"Your step and session are unchanged. Decide when to take this head. Preserve your own commits.", input, issue, verdict, head, source, task)
}

// mergedForward is a refusal of rule 14a as the values its words are composed of: the head the
// report names that a merge forward replaced, "" where it names none; the head that merge left, or
// the newest that landed; and the instruction, to wait for the landed message, to make the merge
// where the reporting agent also works the asked role's step (own), or else to work at head now.
// review is whether the reporting step, the step the task stands at, is of the type review: the
// reviewer, or a role of type review the deployment or the plan defines, is told the review
// role's restart (as the Lean copy's `mergedForward.review`).
type mergedForward struct {
	issue    string
	role     string
	reported Phase
	number   int64
	head     string
	base     string
	replaced string
	landed   string
	wait     bool
	own      string
	review   bool
}

func (f mergedForward) words() string {
	var clause string
	if f.replaced == "" {
		clause = fmt.Sprintf("names no head, so it says nothing about which head its work judged, and a merge of %s forward landed at head %s",
			f.base, f.landed)
	} else {
		clause = fmt.Sprintf("is at head %s, and a merge of %s forward replaced that head with head %s", f.replaced, f.base, f.landed)
	}
	again := "complete again at that head"
	if word, _ := handoffOf(f.reported); word != "" {
		again = fmt.Sprintf("complete again with this phase's %s report, its `head` set to that head", word)
	}
	var next string
	switch {
	case f.wait:
		next = fmt.Sprintf("Pull request #%d stands at head %s now, and the merge of %s forward onto head %s is asked and has not landed. Wait for the daemon's message that this merge landed, do the phase's work at the new head that message names, then %s; this completion changed nothing",
			f.number, f.head, f.base, f.head, again)
	case f.own != "":
		next = fmt.Sprintf("Pull request #%d stands at head %s now, and the merge of %s forward onto head %s is asked of you, as the %s, and has not landed: the merge is yours to make. Merge %s forward and push it, do the phase's work at the head that merge leaves, then %s; this completion changed nothing",
			f.number, f.head, f.base, f.head, f.own, f.base, again)
	case f.role == Reviewer || f.review:
		since := ""
		if f.replaced != "" {
			since = fmt.Sprintf(" and `git diff %s %s`", f.replaced, f.head)
		}
		next = fmt.Sprintf("Pull request #%d stands at head %s. Your verdict must name the recorded launch head in `LEGION_REVIEW_HEAD`."+
			" If that is not head %s, save staged and unstaged tracked edits (`git diff --binary HEAD`), untracked files and evidence under `$TMPDIR` before a merge or relaunch."+
			" Before the shared write, tell the implementer which paths you changed and where you saved them through its role topic."+
			" If pod or disk replacement would delete `$TMPDIR`, attach the saved diff, files and evidence to Dispatch."+
			" Then end this turn with no review: the daemon starts your process again at head %s."+
			" A kept session does not preserve uncommitted files."+
			" At recorded head %s, use ordinary tools to check the full pull request with `git diff \"$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD\"`"+
			" and the merge with `git show --remerge-diff %s`%s."+
			" Name the recorded base, head and range, and distinguish recorded reads from edited builds, tests and debugging."+
			" Record the source commit and local edits for each run, then %s. This completion changed nothing",
			f.number, f.head, f.head, f.head, f.head, f.landed, since, again)
	default:
		next = fmt.Sprintf("Pull request #%d stands at head %s now. Read what the merge changed with `git show --remerge-diff %s`, do the phase's work at head %s, then %s; this completion changed nothing",
			f.number, f.head, f.landed, f.head, again)
	}
	return fmt.Sprintf("the %s's completion of phase %s of %s %s. %s", f.role, f.reported, f.issue, clause, next)
}
