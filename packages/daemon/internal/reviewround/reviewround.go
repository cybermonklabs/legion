// Package reviewround writes the sentences that end each task of a worker that reviews, and reads
// them back. A reviewer's task ends with two (Sentences): the commit the reviewer's newest recorded
// deciding review read, and the entry of its round. Two places write them, and both through
// Sentences: the workflow, onto each task of the reviewer it queues (workflow's
// namingTheReviewRound) and onto a reviewer's start queued for news alone, which the daemon's start
// executor names when it composes that task (workflow.RoundTask, from the daemon's newsForStart);
// and the claim's send of a task that no such queue named, a task the release before this one
// queued or an operator wrote (supervise's Delivery.message), which names neither. Only the
// workflow writes the commit a review step of a role of the deployment or of the plan names
// (CommitSentence), and the newest commit another agent reviewed on the same task and role where
// this agent has no review of its own (AnotherAgentsSentence); the claim's send writes neither.
// Review history survives agent changes at the same place; a new generation clears it. One reads
// the reviewer's two sentences, or a review step's commit alone, back off a task's end, through
// Split: the daemon's render of a task that carries news of the approved design puts that news
// before them so that they stay last.
package reviewround

import (
	"strconv"
	"strings"
)

// CommitLabel labels the commit a reviewer's task names (record.PhaseRow.ReviewedHead). The
// reviewer's prompt and the merge gate of skill://legion-worker name it to the reviewer, and the
// tests of the packages that read a reviewer's task name it by this constant rather than type it
// again.
const CommitLabel = "Last reviewed commit"

// EntryLabel labels the entry of the round a reviewer's task names (record.PhaseRow.Entry). The
// reviewer writes that number into the Legion footer of each review it submits for the task
// (intake.PullRequestReview.LegionEntry), and only a review that names the entry that stands moves
// the commit the reviewer read (workflow's reviewedCommitStays).
const EntryLabel = "Review entry"

// none is what each of the reviewer's two sentences names where there is no value for it: no
// commit, or no entry. A commit is 40 hexadecimal characters and an entry a number, so neither is
// ever this word.
const none = "none"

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

// CommitSentence is " Last reviewed commit: <commit>.", the sentence that names the commit a
// reviewer's task names: the first of Sentences, and the one sentence a review step of a role of
// the deployment or of the plan is told where its row holds a commit (workflow's
// namingTheReviewRound). It is the one place that sentence is written.
func CommitSentence(commit string) string {
	return " " + CommitLabel + ": " + commit + "."
}

// Sentences is the two sentences that end a reviewer's task, in this order:
// " Last reviewed commit: <commit>." (CommitSentence) and " Review entry: <entry>.", each naming
// `none` where commit is "" or entry is not above 0. It is the one place the entry's sentence is
// written.
func Sentences(commit string, entry int64) string {
	if commit == "" {
		commit = none
	}
	named := none
	if entry > 0 {
		named = strconv.FormatInt(entry, 10)
	}
	return CommitSentence(commit) + " " + EntryLabel + ": " + named + "."
}

// Split is task cut before the sentences that end it: body, the text before them, and sentences,
// the sentences exactly as they stand, with named true. It reads only two forms, each at the
// task's very end with nothing after its last period. One is the reviewer's two sentences as
// Sentences writes them: a commit spelled as a head is (IsHead, the spelling a review's Legion
// footer must give for the record to keep it) or `none`, then an entry above 0 in digits or
// `none`. The other is the one sentence of a review step's commit alone, as CommitSentence writes
// it, its commit spelled as a head is, never `none`. Any other task answers task whole, "" and
// false, so a task whose earlier text quotes the words, a retry's reason among it, is never cut
// there.
func Split(task string) (body, sentences string, named bool) {
	label := " " + CommitLabel + ": "
	at := strings.LastIndex(task, label)
	if at < 0 {
		return task, "", false
	}
	rest := task[at+len(label):]
	// The one sentence of a review step's commit alone, as CommitSentence writes it.
	if commit, last := strings.CutSuffix(rest, "."); last && IsHead(commit) {
		return task[:at], task[at:], true
	}
	// The reviewer's two sentences.
	commit, entry, ok := strings.Cut(rest, ". "+EntryLabel+": ")
	if !ok || !(commit == none || IsHead(commit)) {
		return task, "", false
	}
	entry, ok = strings.CutSuffix(entry, ".")
	if !ok {
		return task, "", false
	}
	var number int64
	if entry != none {
		var err error
		if number, err = strconv.ParseInt(entry, 10, 64); err != nil {
			return task, "", false
		}
	}
	// The two sentences as Sentences writes them from what was read. An entry it never writes
	// leaves the task whole: zero or below, which it writes `none`, and a number with a sign or a
	// leading zero. A commit of `none` reads as no commit, which it writes `none` too.
	if Sentences(commit, number) != task[at:] {
		return task, "", false
	}
	return task[:at], task[at:], true
}

// IsHead says whether commit is spelled as GitHub spells every head it reports: exactly 40
// lowercase hexadecimal characters. Nothing shorter is compared with a head, since a prefix names
// a commit only by chance. It is the one test of that spelling: the head a review's Legion footer
// names is read through it (intake.PullRequestReview.LegionHead), and workflow's
// namingTheReviewRound reads a deployment review step's recorded commit through it before calling
// CommitSentence, so every commit either form writes is one Split reads back.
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
