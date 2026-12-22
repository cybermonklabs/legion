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

// earlyMergeWords are the words of the pr-merged notice: task's own pull request pr of issue merged
// to main while the task stood at phase, outside its merge (the engine's merged handler).
func earlyMergeWords(pr PullRequest, issue, task string, phase Phase) string {
	return fmt.Sprintf("pull request %s of %s merged while its task %q was in %s, not merging", prName(pr.Repo, pr.Number), issue, task, phase)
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

// commentReviewsDecideNothing is what a stuck round's words say of the review App's reviews under
// PullRequest.CommentReviews, where the reviewer's verdict at its completion decides its round.
const commentReviewsDecideNothing = "under review_on_github comment no review of the review App decides a round"

// verdictEnds is what ends a round stuck on another head's approval under
// PullRequest.CommentReviews, where the reviewer decides by the verdict of its completion and not
// on GitHub.
func verdictEnds(head string) string {
	return fmt.Sprintf("only the reviewer's verdict at its completion at %s or a REQUEST_CHANGES ends the round", head)
}

func personApprovalUnreadWords(completedAt, approved string, pr PullRequest) string {
	if completedAt == "" {
		completedAt = "no head"
	}
	ends := fmt.Sprintf("only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round", pr.Head)
	if pr.CommentReviews {
		ends = verdictEnds(pr.Head)
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: %s",
		approved, prName(pr.Repo, pr.Number), completedAt, ends)
}

func undecidedWords(d ReviewDecision, pr PullRequest) string {
	words := fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing",
		prName(pr.Repo, pr.Number), pr.Head)
	if pr.CommentReviews {
		words = fmt.Sprintf("the reviewer completed its round on pull request %s with no verdict that decides it: %s, so only the reviewer's verdict approve or changes at its completion at head %s, or an APPROVE of that head or a REQUEST_CHANGES from an account with write access to the repository, ends the round",
			prName(pr.Repo, pr.Number), commentReviewsDecideNothing, pr.Head)
	}
	if d.Refused != "" {
		words += "; a review that would otherwise have decided this round was set aside - " + d.Refused
	}
	return words
}

func setAsideWords(approved string, pr PullRequest) string {
	ends := fmt.Sprintf("only an APPROVE of %s or a REQUEST_CHANGES ends the round", pr.Head)
	if pr.CommentReviews {
		ends = verdictEnds(pr.Head)
	}
	return fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so %s",
		approved, prName(pr.Repo, pr.Number), pr.Head, ends)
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
