// Package reviewround writes the sentences that end each task of a worker that reviews, and reads
// them back. The built-in reviewer's task names the commit its agent last reviewed or `none`
// (RoundSentence). A plan-defined review step names its own agent's reviewed commit
// (CommitSentence) or, if it has none, the commit another agent reviewed on the same task and
// role (AnotherAgentsSentence). The other agent's commit is context, not the agent's own review
// range. The daemon can put approved-design news before the final review sentence so it stays
// at the end of the task.
//
// Contract tells the built-in reviewer what decides the round and how to finish it, even when a
// repository role file replaces the built-in prompt. The daemon adds it to the reviewer's tasks
// (supervise's Delivery.message) and held messages (deliverHeld). MovedHeadFix tells the architect
// how to retry a review whose assigned pull request moved.
package reviewround

import "strings"

// CommitLabel labels the commit a reviewer's task names (record.PhaseRow.ReviewedHead). The
// reviewer's prompt names it to the reviewer, and the tests of the packages that read a
// reviewer's task name it by this constant rather than type it again.
const CommitLabel = "Last reviewed commit"

// LaunchHeadLabel labels the recorded head a reviewer's process was launched at
// (supervise.Claim.ReviewLaunchHead, the commit LEGION_REVIEW_HEAD names), which each prompt to
// a reviewer names as `Recorded review head: <sha>.`: a task just before the sentence
// RoundSentence writes, the record of a relaunch after its own sentence (supervise's
// Delivery.message). The tests that read a reviewer's prompt name it by this constant.
const LaunchHeadLabel = "Recorded review head"

// anotherAgentLabel labels the commit another agent's review on the same task read, which a review
// step's task names where the step's own row holds no commit (record.AnotherAgentsReview): its
// agent has no deciding review of its own on the task, so it names no commit of its own and reads
// the whole change, and this sentence lets it see what changed since the other agent's review.
const anotherAgentLabel = "Commit another agent's review read"

// AnotherAgentsSentence is " Commit another agent's review read: <commit>.", and "" where commit
// is "".
func AnotherAgentsSentence(commit string) string {
	if commit == "" {
		return ""
	}
	return " " + anotherAgentLabel + ": " + commit + "."
}

// none is what the reviewer's sentence names where there is no commit. A commit is 40 hexadecimal
// characters, so it is never this word.
const none = "none"

// RoundSentence is the sentence that ends a reviewer's task, " Last reviewed commit: <commit>."
// (CommitSentence), naming `none` where commit is "".
func RoundSentence(commit string) string {
	if commit == "" {
		commit = none
	}
	return CommitSentence(commit)
}

// CommitSentence is the sentence " Last reviewed commit: <commit>.", naming commit as it is given.
// The workflow writes it for a plan-defined review step only where its agent has a reviewed head.
func CommitSentence(commit string) string {
	return " " + CommitLabel + ": " + commit + "."
}

// Split is task cut before the sentence that ends it: body, the text before it, and sentence, the
// sentence exactly as it stands, with named true. It reads the one form CommitSentence writes, at
// the task's very end with nothing after its period, its commit spelled as a head is (IsHead) or
// `none`, which only the reviewer's sentence names. Any other task answers task whole, "" and
// false, so a task whose earlier text quotes the words, a retry's reason among it, is never cut
// there.
func Split(task string) (body, sentence string, named bool) {
	label := " " + CommitLabel + ": "
	at := strings.LastIndex(task, label)
	if at < 0 {
		return task, "", false
	}
	commit, last := strings.CutSuffix(task[at+len(label):], ".")
	if !last || commit != none && !IsHead(commit) {
		return task, "", false
	}
	return task[:at], task[at:], true
}

// IsHead reports whether the review round can use commit: a SHA-1 object ID of exactly 40
// lowercase hexadecimal characters. A head of 64 digits is refused at review assignment,
// since the reviewer's object store only supports SHA-1. Both the submitted review and a
// plan-defined review step's final commit sentence use this check.
func IsHead(commit string) bool {
	if len(commit) != 40 {
		return false
	}
	for _, c := range []byte(commit) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Contract is the paragraph each prompt of the reviewer carries (supervise's Delivery.message,
// before a task's round sentence) and each message the daemon holds for it ends with (the daemon's
// deliverHeld): what decides a round, and how a round it decides ends. Each review goes through the
// `legion` tool's submit_review, which the daemon posts as the review App at the head it recorded
// for that pull request and records as the reviewer's (record.SubmittedReview), and one
// handoff_complete then carries the `review` handoff as its report. head is the head the
// reviewer's process was launched at (a full commit, or "" where none is known), which the
// handoff names and which the reviewer judges alone.
//
// Only a move of the own pull request's head ends the reviewer's turn undecided: the daemon starts
// the reviewer again at that head (supervise's reviewHeadHolds), and its first prompt there carries
// this paragraph for the new head (supervise's leftReviewHead and launchedAtAnotherHead). A role's
// own text can replace the reviewer's, so the daemon's prompt, not the role's text, carries what
// the daemon reads.
//
// comment is the project's `review_on_github: comment` (config's Project.CommentReviews): its
// reviewer submits each review as a `COMMENT`, which decides nothing, and its completion's verdict,
// at the head it names, decides the round (workflow's PullRequest.CommentReviews). The paragraph
// then says so.
func Contract(head string, comment bool) string {
	read := "the head you read"
	if head != "" {
		read = "`" + head + "`"
	}
	var rules string
	if comment {
		rules = "\n\nSubmit each review as a `COMMENT`, which decides nothing: the verdict of your `handoff_complete` decides your round. " +
			"In a round you decide, submit each review with the `legion` tool's `submit_review`: `event` `comment`, `body`, every inline finding in `comments`, and the pull request where it is not your task's own. " +
			"Legion posts it as the review App at the head it recorded for that pull request, and records that the review is yours. " +
			"Then call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ", your verdict, `approve` or `changes`, and `commit` set to " + read + ". "
	} else {
		rules = "\n\nOnly an `APPROVE` or a `REQUEST_CHANGES` review decides your round: a `COMMENT` decides nothing. " +
			"In a round you decide, submit each review with the `legion` tool's `submit_review`: `event` `approve` or `request_changes`, `body`, every inline finding in `comments`, and the pull request where it is not your task's own. " +
			"Legion posts it as the review App at the head it recorded for that pull request, and records that the review is yours. " +
			"Then call `handoff_complete` with your `review` handoff as `report`, its `head` " + read + ". "
	}
	return rules +
		"Where your pull request's head is no longer " + read + ", end the turn with no review and no completion. " +
		"Where Legion starts your process again at another head, the paragraph it gives you then names that head."
}

// MovedHeadFix is the clause that ends the failure of a reviewer's launch refused, past the bound
// of its wait, because GitHub answers the pull request its architect assigned at another head than
// the one assigned (the daemon's readReviewBase): the head GitHub answers is the architect's to
// assign (assign_review), and the route that records that assignment (api's reviewAssign) retries
// the failed reviewer. It is text for the architect alone: the route reads which failure that is
// off the claim's cause (supervise.CauseAssignedHeadMoved), never off this clause, which any
// launch error can quote.
const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
