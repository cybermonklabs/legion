package workflow

import (
	"fmt"
	"time"
)

const byCompletion = "the reviewer's completion"

func prName(repo string, number int64) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

const headChecksUnrecorded = "GitHub's read of the head found no check of it running, and no CI settlement of it is recorded"

func stuckMergeStateWords(pr PullRequest, outcome mergeOutcome) string {
	held := ""
	switch outcome {
	case mergeWaitsToldNullMergeable:
		held = fmt.Sprintf(" GitHub has answered `mergeable` null for it on %d read(s) in a row since %s, and has not computed whether it merges cleanly into its base; the daemon reads it again.",
			pr.NullMergeableReads, time.UnixMilli(int64(pr.NullMergeableSince)).UTC().Format(time.RFC3339))
	case mergeWaitsToldReviewRequested:
		held = fmt.Sprintf(" GitHub holds %d review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet.", pr.ReviewRequests)
	}
	checks := pr.Checks
	if checks == "" {
		checks = headChecksUnrecorded
	}
	return fmt.Sprintf("the reviewer's approval stands on head %s of pull request %s, and GitHub reports that head %s.%s %s",
		pr.Head, prName(pr.Repo, pr.Number), pr.MergeState, held, checks)
}

const commentReviewsDecideNothing = "under review_on_github comment no review of the review App decides a round"

const commentReviewDecider = "only an account with write access to the repository can decide the round on GitHub"

func personApprovalUnreadWords(completedAt, approved string, pr PullRequest) string {
	if completedAt == "" {
		completedAt = "no head"
	}
	ends := fmt.Sprintf("only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round", pr.Head)
	if pr.CommentReviews {
		ends = "only a REQUEST_CHANGES from an account with write access to the repository ends the round"
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: %s",
		approved, prName(pr.Repo, pr.Number), completedAt, ends)
}

func undecidedWords(d ReviewDecision, pr PullRequest) string {
	words := fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing",
		prName(pr.Repo, pr.Number), pr.Head)
	if pr.CommentReviews {
		words = fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: %s, so %s. A deciding review must be an approval of head %s or a request for changes",
			prName(pr.Repo, pr.Number), commentReviewsDecideNothing, commentReviewDecider, pr.Head)
	}
	if d.Refused != "" {
		words += "; a review that would otherwise have decided this round was set aside - " + d.Refused
	}
	return words
}

func setAsideWords(approved string, pr PullRequest) string {
	return fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s",
		approved, prName(pr.Repo, pr.Number), pr.Head)
}

func stuckRoleMessageWords(reason string) string {
	return "The round you approved is stuck: " + reason + "."
}

func roundWords(task string, place int64) string {
	return fmt.Sprintf("task %s's review round at place %d has answered nothing: no task moved and none returned. "+
		"Approve the task's own pull request or request changes there if you have not; if you have, the round waits on GitHub. "+
		"The architect is told if the round stays open.", task, place)
}
