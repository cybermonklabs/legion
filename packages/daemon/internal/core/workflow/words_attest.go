package workflow

import (
	"fmt"
	"strings"
)

const (
	noInputsWords            = "this step attests no implementation inputs. Nothing was recorded."
	passNamesFailedWords     = "a passing report cannot name failedTasks. Nothing was recorded."
	failedNeedRejectionWords = "an approval cannot report failed implementation inputs; nothing was recorded"
	attestationWaitingWords  = "This step waits for its inputs or its gate. Nothing was recorded."
	inputRunningWords        = "An implementation input has not passed at a recorded head. Nothing was recorded."
	staleReadRemedy          = "The ancestry read does not match the current step or its inputs. Legion did not complete the step. " +
		"Call `legion` with `op: read_record`. Find your current step and task branch in `record.tasks`. " +
		"If you still owe the step, use the current head of its task branch. " +
		"If the branch was deleted after its pull request merged, use the recorded `pullRequest.head`. " +
		"To retry the same completion, resend its original `report` unchanged if it had one. " +
		"For a new completion that takes `report`, set `head` in that JSON to the full commit hash you checked. " +
		"If the step takes no `report`, omit it. The tool uses the task workspace's `@-` for the commit. " +
		"Then call `legion` with `op: handoff_complete`. " +
		"This lets the daemon check ancestry for the current entry, attempt and submitted head."
	rejoinReason = "Your task's pinned input commits changed; your brief lists the new ones. " +
		"If your brief tells you to prepare the branch, merge those commits into it and push it first. " +
		"Check that the pull request's head has every pinned input commit in its history. " +
		"If the pull request or an input commit is still missing, tell the architect, who sends the task back to the step that prepares its pull request."
	readOnlyRecheckReason = "Read the newly pinned input again in the issue's working copy."
)

func failedTaskInvalidWords(id, task string) string {
	return fmt.Sprintf("failedTasks names %q, which is not a distinct implementation input of task %s. Nothing was recorded.", id, task)
}

func staleReadWords(runs []Run, t Task, run Run, r Report, expected []Input) string {
	field := staleReadField(runs, t, run, r, expected)
	if _, _, other := otherStepOfEntry(runs, r, r.Entry, run); other {
		return field + ": " + NotCurrentStepInstruction
	}
	return field + ". " + staleReadRemedy
}

func staleReadField(runs []Run, t Task, run Run, r Report, expected []Input) string {
	read := r.Read
	switch {
	case read.Task != t.ID:
		return fmt.Sprintf("the ancestry read is of task %s, and this completion is of task %s; nothing was recorded", read.Task, t.ID)
	case read.Position != t.At:
		return fmt.Sprintf("the ancestry read is of step %d of task %s, and the task stands at step %d; nothing was recorded", read.Position, t.ID, t.At)
	case read.Entry != run.Entry:
		return fmt.Sprintf("the ancestry read is of entry %d, and step %d of task %s runs at entry %d; nothing was recorded", read.Entry, t.At, t.ID, run.Entry)
	case entryStale(runs, run, r):
		if task, place, other := otherStepOfEntry(runs, r, r.Entry, run); other {
			return fmt.Sprintf("this completion is of entry %d, the entry of the run of step %d of task %s, and step %d of task %s runs at entry %d; nothing was recorded",
				r.Entry, place, task, t.At, t.ID, run.Entry)
		}
		return fmt.Sprintf("this completion is of entry %d, and step %d of task %s runs at entry %d; nothing was recorded", r.Entry, t.At, t.ID, run.Entry)
	case read.Attempt != t.JoinAttempt:
		return fmt.Sprintf("the ancestry read is of join attempt %d of task %s, and its join is at attempt %d now; nothing was recorded",
			read.Attempt, t.ID, t.JoinAttempt)
	case read.Head != r.Commit:
		return fmt.Sprintf("the ancestry read is of head %s, and this completion is at commit %s; nothing was recorded", read.Head, r.Commit)
	}
	return fmt.Sprintf("the ancestry read compared the input heads %s, and step %d of task %s attests %s now; nothing was recorded",
		inputHeads(read.Inputs), t.At, t.ID, inputHeads(expected))
}

func inputHeads(inputs []Input) string {
	named := make([]string, len(inputs))
	for i, in := range inputs {
		named[i] = in.Key + " at " + in.Head
	}
	return "[" + strings.Join(named, ", ") + "]"
}

func failedTasksRequiredWords(task string, inputs []string) string {
	return fmt.Sprintf("task %s reads implementation tasks %v; its failure must identify every failed input with failedTasks. Nothing was recorded.", task, inputs)
}

func oldHeadWords(head, task, source string) string {
	return fmt.Sprintf("read head %s has no proof that it contains task %s at %s; nothing was recorded", head, task, source)
}

func mergedDefectWords(issue, task string, place int64, role, failed, summary, record string, noRun bool) string {
	source := "record " + record
	if noRun {
		source += ", no run of the step was open"
	}
	return fmt.Sprintf("Step %d (%s) of task %s of %s failed task %s, whose work is already on main, so no return can take it back. Its report (%s): %s",
		place, role, task, issue, failed, source, summary)
}

func failureOnMainWords(pull, head, task string, failed []string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task that step fails, %v, counts as merged, so no return can take that work back. Nothing was sent back. "+
		"Complete this step with its failure, naming those tasks: Legion records a defect of the issue for each, which the issue's next change carries, and the step goes on as after a pass.", pull, head, task, failed)
}

func ownWorkOnMainWords(pull, head, task string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task that step fails, %v, counts as merged, so no return can take that work back. Nothing was sent back. "+
		"Complete this step: Legion records a defect of the issue, which the issue's next change carries, and the step goes on as after a pass. Send no failed_tasks unless this step reads another task's work and that work failed.", pull, head, task, []string{task})
}

func linkedUndecidedWords(pull, head, task string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and task %s's own pull request holds no review decision of this round, so the request names no task that step fails. Nothing was recorded. "+
		"Review task %s's own pull request: approve it, or request changes there and name the tasks that fail.", pull, head, task, task, task)
}

func closedPullRequestWords(task string, pr PullRequest) string {
	return fmt.Sprintf("pull request %s of task %s is closed without merging, so this completion cannot move the task; nothing was recorded. "+
		"Your architect was told of the close and decides this issue's phase. Open a pull request of the task's branch to its base and complete again.",
		prName(pr.Repo, pr.Number), task)
}

func mergedAtAnotherHeadWords(task, commit string, pr PullRequest) string {
	next := fmt.Sprintf("otherwise tell your architect what %s lacks: it stops task %s with stop_task, then gives a plan version with a new task in its place for that work.", pr.Head, task)
	return fmt.Sprintf("pull request %s of task %s is merged at head %s, not at this completion's commit %s, so this completion cannot move the task; nothing was recorded. "+
		"If %s holds your work, complete again with a report whose head is %s; %s",
		prName(pr.Repo, pr.Number), task, pr.Head, commit, pr.Head, pr.Head, next)
}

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
