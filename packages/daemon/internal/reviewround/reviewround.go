// Package reviewround writes the sentences that end each task of a worker that reviews, and reads
<<<<<<< HEAD
// them back. A reviewer's task ends with one (RoundSentence): the commit the reviewer's newest
// recorded deciding review read, or `none`. A task of a review step of a role the deployment or the
// plan defines ends with one where that step's row holds a commit (CommitSentence): a deployment
// role's row holds the commit its step's newest run read, and a plan role's row holds its agent's
// newest review whose commit is spelled as a head; where its row holds none, it ends with the
// newest commit another agent reviewed on the same task and role, if any (AnotherAgentsSentence).
// Review history survives agent changes at the same place; a new generation clears it. Two places
// write the reviewer's sentence, and both through RoundSentence: the workflow, onto each task of
// the reviewer it queues (workflow's namingTheReviewRound) and onto a reviewer's start queued for
// news alone, which the daemon's start executor names when it composes that task
// (workflow.RoundTask, from the daemon's newsForStart); and the claim's send of a task that no such
// queue named, a task the release before this one queued or an operator wrote (supervise's
// Delivery.message), which names `none`. One reads the sentence back off a task's end, through
// Split: the daemon's render of a task that carries news of the approved design, which puts that
// news before it so that it stays the task's last.
||||||| merged common ancestors
// them back. A reviewer's task ends with one (RoundSentence): the commit the reviewer's newest
// recorded deciding review read, or `none`. A task of a review step of a role the deployment or the
// plan defines ends with one where that step's row holds a commit (CommitSentence): a deployment
// role's row holds the commit its step's newest run read, and a plan role's row holds its agent's
// newest review whose commit is spelled as a head; where its row holds none, it ends with the
// newest commit another agent reviewed on the same task and role, if any (AnotherAgentsSentence).
// Review history survives agent changes at the same place; a new generation clears it. Two places
// write the reviewer's sentence, and both through RoundSentence: the workflow, onto each task of
// the reviewer it queues (workflow's namingTheReviewRound) and onto a reviewer's start queued for
// news alone, which the daemon's start executor names when it composes that task
// (workflow.RoundTask, from the daemon's newsForStart); and the claim's send of a task that no such
// queue named, a task the release before this one queued or an operator wrote (supervise's
// Delivery.message), which names `none`. One reads the sentence back off a task's end, through
// Split: the daemon's render of a task that carries news of the approved design, which puts that
// news before it so that it stays the task's last. The package also holds the clause that ends the
// failure of a reviewer whose assigned pull request moved (MovedHeadFix).
=======
// them back. The reviewer's task names the commit its agent last reviewed or `none`
// (RoundSentence). A plan-defined review step names its own agent's reviewed commit
// (CommitSentence), or the commit another agent reviewed on the same task and role
// (AnotherAgentsSentence). The daemon puts approved-design news before the final sentence
// so it remains at the end of the task.
//
// MovedHeadFix tells the architect how to retry a review whose assigned pull request moved.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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

<<<<<<< HEAD
// IsHead says whether commit is a head a review round can name: exactly 40 lowercase hexadecimal
// characters, a SHA-1 commit. GitHub also names a SHA-256 repository's heads in 64 digits
// (commitid.Valid, which intake, workflow and the defects route take), but a reviewer's launch
// reads its commits through the review object store, a SHA-1 repository
// (workspace/review_object.go's `--object-format=sha1`). Widen this only with that store.
// Nothing shorter is compared with a head, since a prefix names a commit only by chance. It is the
// one test of that spelling: the head the daemon records with a review it submits is held to it
// (record.SubmittedReview), and workflow's namingTheReviewRound reads a deployment review step's
// recorded commit through it before calling CommitSentence, so every commit either form writes is
// one Split reads back.
||||||| merged common ancestors
// IsHead says whether commit is a head a review round can name: exactly 40 lowercase hexadecimal
// characters, a SHA-1 commit. GitHub also names a SHA-256 repository's heads in 64 digits
// (commitid.Valid, which intake, workflow and the defects route take), but a reviewer's launch
// reads its commits through the review object store, a SHA-1 repository
// (workspace/review_object.go's `--object-format=sha1`), so a head of 64 digits is refused here, at
// assignment (`400 INVALID_HEAD`), rather than at the launch. Widen this only with that store.
// Nothing shorter is compared with a head, since a prefix names a commit only by chance. It is the
// one test of that spelling: the head the daemon records with a review it submits is held to it
// (record.SubmittedReview), and workflow's namingTheReviewRound reads a deployment review step's
// recorded commit through it before calling CommitSentence, so every commit either form writes is
// one Split reads back.
=======
// IsHead reports whether the review round can use commit: a SHA-1 object ID of exactly 40
// lowercase hexadecimal characters. A head of 64 digits is refused at review assignment,
// since the reviewer's object store only supports SHA-1. Both the submitted review and a
// plan-defined review step's final commit sentence use this check.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
