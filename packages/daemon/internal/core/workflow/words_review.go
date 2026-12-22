package workflow

import (
	"fmt"
	"time"
)

const byCompletion = "the reviewer's completion"

const (
	byAnswer           = "the reviewer's review"
	byOtherReview      = "a review that is not the reviewer's answer"
	byMergeState       = "GitHub's merge state for the head"
	byMergeStateUnread = "a read of GitHub's merge state for the head that failed"
	byDraft            = "GitHub's draft flag of the pull request"
	byPush             = "a push"
)

func reviewAlreadyDecidedWords(d ReviewDecision) string {
	verdict := "approve"
	if d.State == DecisionChangesRequested {
		verdict = "changes"
	}
	return fmt.Sprintf("This review run already recorded %s at commit %s. A new verdict requires a new review run. Nothing was recorded.", verdict, d.Head)
}

func mergeMayWords(pr PullRequest, head string) string {
	return fmt.Sprintf("The approval of pull request %s reads yes at head %s: merge that head only.", prName(pr.Repo, pr.Number), head)
}

func mergeHoldWords(pr PullRequest, why string) string {
	return fmt.Sprintf("Do not merge pull request %s now: %s.", prName(pr.Repo, pr.Number), why)
}

func rerunWords(t Task, why string) string {
	if t.State == TaskPassed {
		head := t.PullHead
		if head == "" {
			head = t.JoinedHead
		}
		return fmt.Sprintf("Task %s passed its last step. Your pass went stale. Run your step again at %s.", t.ID, head)
	}
	return fmt.Sprintf("Task %s waits at its merge: %s. Your step's pass went stale. Run the step again at the task's head; "+
		"the merger can merge once the stale steps pass again.", t.ID, why)
}

// replacedWhy is why t, standing at its merge, owes the review round of its own pull request
// (resetForReplacement): that pull request replaced the one its merge stood on (Task.MergePull) and
// holds no approval of its own.
func replacedWhy(t Task) string {
	return fmt.Sprintf("pull request %s replaced pull request %s and holds no approval of its own",
		prName(t.PullRepo, t.PullNumber), prName(t.PullRepo, t.MergePull))
}

func prName(repo string, number int64) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// stuckMergeStateWords names the head, its merge state, what holds it as outcome names it (a run of
// null `mergeable` reads, its time read as Unix milliseconds, or the review requests open), and the
// check runs GitHub reported on it.
func stuckMergeStateWords(pr PullRequest, outcome mergeOutcome) string {
	held := ""
	switch outcome {
	case mergeWaitsToldNullMergeable:
		held = fmt.Sprintf(" GitHub has answered `mergeable` null for it on %d read(s) in a row since %s, and has not computed whether it merges cleanly into its base; the daemon reads it again.",
			pr.NullMergeableReads, time.UnixMilli(int64(pr.NullMergeableSince)).UTC().Format(time.RFC3339))
	case mergeWaitsToldReviewRequested:
		held = fmt.Sprintf(" GitHub holds %d review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet.", pr.ReviewRequests)
	}
	return fmt.Sprintf("the reviewer approved head %s on pull request %s, and GitHub reports that head %s rather than one it would merge.%s %s. The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open",
		pr.Head, prName(pr.Repo, pr.Number), pr.MergeState, held, pr.Checks)
}

func verdictEnds(head string) string {
	return fmt.Sprintf("complete the review with approve or changes and commit %s through handoff_complete; GitHub reviews do not decide the round", head)
}

func undecidedWords(pr PullRequest) string {
	return fmt.Sprintf("the reviewer has not recorded a verdict on pull request %s: %s", prName(pr.Repo, pr.Number), verdictEnds(pr.Head))
}

func linkedReadWords(pr PullRequest) string {
	return fmt.Sprintf("the completed review did not decide head %s of linked pull request %s: start a new review run to read that head",
		pr.Head, prName(pr.Repo, pr.Number))
}

func setAsideWords(approved string, pr PullRequest) string {
	return fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so %s",
		approved, prName(pr.Repo, pr.Number), pr.Head, verdictEnds(pr.Head))
}

func stuckRoleMessageWords(reason string) string {
	return "The round you approved is stuck: " + reason + "."
}
