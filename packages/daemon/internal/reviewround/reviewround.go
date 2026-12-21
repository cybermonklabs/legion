// Package reviewround writes the sentences that end each task of a worker that reviews, and reads
// them back. The reviewer's task names the commit its agent last reviewed or `none`
// (RoundSentence). A plan-defined review step names its own agent's reviewed commit
// (CommitSentence), or the commit another agent reviewed on the same task and role
// (AnotherAgentsSentence). The daemon puts approved-design news before the final sentence
// so it remains at the end of the task.
//
// MovedHeadFix tells the architect how to retry a review whose assigned pull request moved.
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

// IsHead says whether commit is spelled as GitHub spells every head it reports: exactly 40
// lowercase hexadecimal characters. Nothing shorter is compared with a head, since a prefix names
// a commit only by chance. It is the one test of that spelling: the head the daemon records with a
// review it submits is held to it (record.SubmittedReview), and workflow's namingTheReviewRound
// reads a plan-defined review step's recorded commit through it before calling CommitSentence.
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

// MovedHeadFix is the clause that ends the failure of a reviewer's launch refused, past the bound
// of its wait, because GitHub answers the pull request its architect assigned at another head than
// the one assigned (the daemon's readReviewBase): the head GitHub answers is the architect's to
// assign (assign_review), and the route that records that assignment (api's reviewAssign) retries
// the failed reviewer. It is text for the architect alone: the route reads which failure that is
// off the claim's cause (supervise.CauseAssignedHeadMoved), never off this clause, which any
// launch error can quote.
const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
