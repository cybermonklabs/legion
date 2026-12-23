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
	rejoinReason = "Check that the recorded pull request's head contains every pinned input commit. " +
		"If the pull request or any input commit is missing, ask the architect to have the built-in `implementer` prepare the pull request. " +
		"Ask the architect to add that step if the plan lacks it. " +
		"Do not change the branch."
	readOnlyRecheckReason = "Read the newly pinned input again in the issue's working copy."
)

func failedTaskInvalidWords(id, task string) string {
	return fmt.Sprintf("failedTasks names %q, which is not a distinct implementation input of task %s. Nothing was recorded.", id, task)
}

// staleReadWords is the refusal of r, a report of t's step read against run, whose ancestry read is
// not of what the step attests at r's commit (attestationOf): the first field that differs
// (staleReadField), then what the worker does. Where r is of the run of another step than run's
// (otherStepOfEntry: the step the route resolved for r, or a run in runs of r's claim and role at
// r's entry), the route reads a retry against that step again while the claim serves its entry, so
// the refusal ends the turn as rule 9a's refusal of a report of another step does
// (NotCurrentStepInstruction); else it says how to retry the completion (staleReadRemedy).
func staleReadWords(runs []Run, t Task, run Run, r Report, expected []Input) string {
	field := staleReadField(runs, t, run, r, expected)
	if _, _, other := otherStepOfEntry(runs, r, r.Entry, run); other {
		return field + ": " + NotCurrentStepInstruction
	}
	return field + ". " + staleReadRemedy
}

// staleReadField names the first field of what r read or serves that is not what t's step attests
// at r's commit, r read against run: the read's task, its step, its entry, held to run's, then r's
// own entry where it stands for no entry of run (entryStale, naming the run of another step that
// raised it, where one did), the read's join attempt, its head, held to r's commit, and else the
// input heads it compared, held to expected.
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

// inputHeads is inputs as a refusal names them: each input's key at its head, in their order.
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

func onMainWords(task string, failed []string) string {
	return fmt.Sprintf("task %s fails only implementation inputs %v, and the own pull request of each is merged, so its work is already on main: "+
		"the failure is main's, and no return can take that work back. Pass this step, and tell the architect what fails on main. Nothing was recorded.", task, failed)
}

// ownOnMainWords is the words of a refused failure that would send back task, whose own pull request
// merged to main (ownOnMainFailure).
func ownOnMainWords(task string) string {
	return fmt.Sprintf("task %s's own pull request is merged to main, so its work is already on main: the failure is main's, and no return can take that work back. "+
		"Pass this step (a reviewer approves the pull request first, since a review that requests changes fails the step), and tell the architect what fails on main. Nothing was recorded.", task)
}

// failureOnMainWords is the words told the reviewer of task where a review of the pull request pull
// at head requested changes and every task the review fails, failed, is on main by its own pull
// request.
func failureOnMainWords(pull, head, task string, failed []string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task that step fails, %v, is merged to main as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. "+
		"Approve the pull request, then pass this step, and tell the architect what fails on main.", pull, head, task, failed)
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
// merged head and the route that works. A merge into another issue's branch is no merge of the task
// (record's pickOwnRow and followsMerge), so a pull request of the task's branch to its base takes its
// place; after a merge to main the implementer tells its architect what the merged head lacks, which
// stops the task with stop_task and gives a plan version with a new task in its place.
func mergedAtAnotherHeadWords(task, commit string, pr PullRequest) string {
	next := fmt.Sprintf("otherwise tell your architect what %s lacks: it stops task %s with stop_task, then gives a plan version with a new task in its place for that work.", pr.Head, task)
	if pr.MergedIntoIssueBase {
		next = "otherwise open a pull request of the task's branch to its base and complete again."
	}
	return fmt.Sprintf("pull request %s of task %s is merged at head %s, not at this completion's commit %s, so this completion cannot move the task; nothing was recorded. "+
		"If %s holds your work, complete again with a report whose head is %s; %s",
		prName(pr.Repo, pr.Number), task, pr.Head, commit, pr.Head, pr.Head, next)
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
// review tells the reviewer or a plan review role to restart against the new head.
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
