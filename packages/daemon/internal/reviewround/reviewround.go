// Package reviewround writes and reads the footers of review tasks. The built-in reviewer
// carries its last reviewed commit and round entry; deployment and plan review steps carry
// their own last reviewed commit or another agent's review on the same task. Ending,
// CommitEnding and AnotherAgentsEnding keep these footers outside a rendered record's fields
// and carried-word blocks. Split also reads the prose form stored by earlier releases.
package reviewround

import (
	"strconv"
	"strings"
)

// CommitLabel labels the commit a reviewer's task names (record.PhaseRow.ReviewedHead). The
// reviewer's prompt names it to the reviewer, and the tests of the packages that read a
// reviewer's task name it by this constant rather than type it again.
const CommitLabel = "Last reviewed commit"

// EntryLabel labels the entry of the round a reviewer's task names (record.PhaseRow.Entry). The
// reviewer writes that number into the Legion footer of each review it submits for the task
// (intake.PullRequestReview.LegionEntry), and only a review that names the entry that stands moves
// the commit the reviewer read (workflow's reviewedCommitStays).
const EntryLabel = "Review entry"

// LaunchHeadLabel labels the recorded head a reviewer's process was launched at
// (supervise.Claim.ReviewLaunchHead, the commit LEGION_REVIEW_HEAD names), which each prompt to
// a reviewer names as `Recorded review head: <sha>.`: a task just before the two sentences
// Sentences writes, the record of a relaunch after its own sentence (supervise's
// Delivery.message). The tests that read a reviewer's prompt name it by this constant.
const LaunchHeadLabel = "Recorded review head"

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

// Ending keeps the reviewer's two sentences on the task's last line, outside its record.
func Ending(task, commit string, entry int64) string {
	return ending(task, Sentences(commit, entry))
}

// CommitSentence names the last reviewed commit of a review step.
func CommitSentence(commit string) string {
	return " " + CommitLabel + ": " + commit + "."
}

// CommitEnding keeps a review step's commit on a line outside its record.
func CommitEnding(task, commit string) string {
	return ending(task, CommitSentence(commit))
}

// AnotherAgentsEnding keeps another agent's reviewed commit outside the task's record.
func AnotherAgentsEnding(task, commit string) string {
	return ending(task, AnotherAgentsSentence(commit))
}

func ending(task, sentences string) string {
	if sentences == "" {
		return task
	}
	line := strings.TrimPrefix(sentences, " ")
	if task == "" {
		return line
	}
	return task + "\n" + line
}

// Split reads only a complete footer at the task's end: the reviewer's commit and entry or a
// review step's commit alone. Both the line form and the stored prose form round-trip exactly.
func Split(task string) (body, sentences string, named bool) {
	label := CommitLabel + ": "
	at := strings.LastIndex(task, label)
	if at < 0 {
		return task, "", false
	}
	bodyEnd := at
	if at > 0 {
		if task[at-1] != '\n' && task[at-1] != ' ' {
			return task, "", false
		}
		bodyEnd--
	}
	rest := task[at+len(label):]
	// The one sentence of a review step's commit alone, as CommitSentence writes it.
	if commit, last := strings.CutSuffix(rest, "."); last && IsHead(commit) {
		return task[:bodyEnd], task[bodyEnd:], true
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
	if strings.TrimPrefix(Sentences(commit, number), " ") != task[at:] {
		return task, "", false
	}
	return task[:bodyEnd], task[bodyEnd:], true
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
