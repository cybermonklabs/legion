// Package reviewround writes the sentences that end a review task and reads them back.
// A reviewer's task names its reviewed commit and the entry of its stored run.
// A custom review step names its agent's reviewed commit, or another agent's commit on the task.
// The workflow composes these through Sentences, CommitSentence and AnotherAgentsSentence.
// Split reads the reviewer's pair or a custom step's own commit at the end of a task so news can
// be inserted before them.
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

// Split reads the reviewer's two sentences or a custom step's own commit sentence at task's end.
// Any other text remains whole.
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
