package workflow

import (
	"fmt"
	"time"
)

// byCompletion is the summary of a review-stuck notice the reviewer's completion writes.
const byCompletion = "the reviewer's completion"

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

func personApprovalUnreadWords(completedAt, approved string, pr PullRequest) string {
	if completedAt == "" {
		completedAt = "no head"
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round",
		approved, prName(pr.Repo, pr.Number), completedAt, pr.Head)
}

func undecidedWords(d ReviewDecision, pr PullRequest) string {
	words := fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing",
		prName(pr.Repo, pr.Number), pr.Head)
	if d.Refused != "" {
		words += "; a review that would otherwise have decided this round was set aside - " + d.Refused
	}
	return words
}

func setAsideWords(approved string, pr PullRequest) string {
	return fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so only an APPROVE of %s or a REQUEST_CHANGES ends the round",
		approved, prName(pr.Repo, pr.Number), pr.Head, pr.Head)
}

func stuckRoleMessageWords(reason string) string {
	return "The round you approved is stuck: " + reason + "."
}

// roundWords is what the work point of the obligation of task's review round at place would tell
// its reviewer (openRound): neutral, so it is right for an approval waiting on GitHub too. No
// obligation is opened on the round, so nobody sends it.
func roundWords(task string, place int64) string {
	return fmt.Sprintf("task %s's review round at place %d has answered nothing: no task moved and none returned. "+
		"Approve the task's own pull request or request changes there if you have not; if you have, the round waits on GitHub. "+
		"The architect is told if the round stays open.", task, place)
}
