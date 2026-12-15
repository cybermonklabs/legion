// Package reviewround writes the sentences that end each task of a worker that reviews, and reads
// them back. A reviewer's task ends with two (Sentences): the commit the reviewer's newest recorded
// deciding review read, and the entry of its round. A task of a review step of a role the
// deployment or the plan defines ends with one where that step's row holds a commit
// (CommitSentence): a deployment role's row holds the commit its step's newest run read, and a
// plan role's row holds its agent's newest review whose commit is spelled as a head; where its row
// holds none, it ends with the newest commit another agent reviewed on the same task and role, if
// any (AnotherAgentsSentence). Review history survives agent changes at the same place; a new
// generation clears it. Two places write the reviewer's two, and both through Sentences: the
// workflow, onto each task of the reviewer it queues (workflow's namingTheReviewRound) and onto a
// reviewer's start queued for news alone, which the daemon's start executor names when it composes
// that task (workflow.RoundTask, from the daemon's newsForStart); and the claim's send of a task
// that no such queue named, a task the release before this one queued or an operator wrote
// (supervise's Delivery.message), which names neither. The workflow alone writes the one sentence,
// through CommitSentence or AnotherAgentsSentence, where it writes the reviewer's two (workflow's
// namingTheReviewRound); the claim's send writes none. One reads the reviewer's two or
// CommitSentence's one back off a task's end, through Split: the daemon's render of a task that
// carries news of the approved design, which puts that news before them so that they stay the
// task's last. The package also holds the clause that ends the failure of a reviewer whose
// assigned pull request moved (MovedHeadFix).
package reviewround

import (
	"bytes"
	"encoding/json"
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

// CommitSentence is the sentence " Last reviewed commit: <commit>.", naming commit as it is given.
// It is the one place that sentence is written: the first of the reviewer's two (Sentences), and
// alone the last sentence of a task of a review step of a role the deployment or the plan defines,
// which the workflow writes only where that step's row holds a head (IsHead, workflow's
// namingTheReviewRound).
func CommitSentence(commit string) string {
	return " " + CommitLabel + ": " + commit + "."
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

// Entry is the entry the reviewer's two sentences name, as Split returns them: 0 for `none`, for
// the one sentence of a review step's commit, and for anything Sentences does not write.
func Entry(sentences string) int64 {
	_, named, ok := strings.Cut(sentences, " "+EntryLabel+": ")
	if !ok {
		return 0
	}
	entry, err := strconv.ParseInt(strings.TrimSuffix(named, "."), 10, 64)
	if err != nil || entry < 1 {
		return 0
	}
	return entry
}

// footer is the Legion footer a reviewer ends a deciding review with, in the field order its
// readers expect: intake reads session, head and entry off it (intake.PullRequestReview's
// LegionSession, LegionHead and LegionEntry), and the entry is a JSON string of digits.
type footer struct {
	Session string `json:"session"`
	Phase   string `json:"phase"`
	Head    string `json:"head"`
	Entry   string `json:"entry,omitempty"`
}

// Contract is the paragraph each task of the reviewer carries before its round's sentences
// (supervise's Delivery.message): what decides a round, the order of a round it decides, and the
// footer whose session and head decide it, filled in with session, the reviewer claim's session,
// head, the head its process was launched at (a full commit or ""), and entry, its round's entry
// (0 for none, which leaves the field out). A value it is not given stands as a placeholder that
// the paragraph names. A role's own text can replace the reviewer's, so the daemon's task, not a
// prompt, carries what the daemon reads.
func Contract(session, head string, entry int64) string {
	fill := footer{Session: session, Phase: "review", Head: head}
	if session == "" {
		fill.Session = "<session>"
	}
	if head == "" {
		fill.Head = "<head>"
	}
	if entry > 0 {
		fill.Entry = strconv.FormatInt(entry, 10)
	}
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(fill)
	read := "the head you read"
	if head != "" {
		read = "`" + head + "`"
	}
	text := "\n\nOnly an `APPROVE` or a `REQUEST_CHANGES` review decides your round: a `COMMENT` decides nothing. " +
		"In a round you decide, write your `review` handoff with " + read + " as its head, then submit the review, then call `handoff_complete`. " +
		"Where the pull request's head is no longer " + read + ", end the turn with none of the three. " +
		"End the body of the review with this line, which tells Legion whose review it is and which head and round it decides: " +
		"`<!-- legion: " + strings.TrimSpace(line.String()) + " -->`."
	if session == "" {
		text += " Put your session's id in place of `<session>`."
	}
	if head == "" {
		text += " Put the full 40-character SHA of the head you read in place of `<head>`."
	}
	return text + " Where Legion starts your process again at another head, the line names that head."
}

// MovedHeadFix is the clause that ends the failure of a reviewer's launch refused, past the bound
// of its wait, because GitHub answers the pull request its architect assigned at another head than
// the one assigned (the daemon's readReviewBase): the head GitHub answers is the architect's to
// assign (assign_review), and the route that records that assignment (api's reviewAssign) retries
// the failed reviewer. It is text for the architect alone: the route reads which failure that is
// off the claim's cause (supervise.CauseAssignedHeadMoved), never off this clause, which any
// launch error can quote.
const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
