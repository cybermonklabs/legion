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
// task's last; and the claim's send, which reads the entry the two name (Entry) for the footer.
//
// The package also writes the paragraph each prompt of a reviewer carries before those sentences
// (Contract, which supervise's Delivery.message and the daemon's deliverHeld append): the rules of
// a deciding round and the Legion footer, `<!-- legion: {...} -->`, that the reviewer ends each
// deciding review with, one for each pull request the round names, the task's own and each it
// links (Linked). The footer is the package's: FooterMarker and FooterEnd delimit it, and intake
// reads its session, head and entry back off a review between them (intake.PullRequestReview's
// LegionSession, LegionHead and LegionEntry), and the workflow decides a round only on a review
// whose footer names the head of the pull request it is on.
// IsHead is the one test of how a head is spelled, in the sentences and in the footer alike. The
// package also holds the clause that ends the failure of a reviewer whose assigned pull request
// moved (MovedHeadFix).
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

// IsHead says whether commit is a head a review round can name: exactly 40 lowercase hexadecimal
// characters, a SHA-1 commit. GitHub also names a SHA-256 repository's heads in 64 digits
// (commitid.Valid, which intake, workflow and the defects route take), but a reviewer's launch
// reads its commits through the review object store, a SHA-1 repository
// (workspace/review_object.go's `--object-format=sha1`), so a head of 64 digits is refused here, at
// assignment (`400 INVALID_HEAD`), rather than at the launch. Widen this only with that store.
// Nothing shorter is compared with a head, since a prefix names a commit only by chance. It is the
// one test of that spelling: the head a review's Legion footer names is read through it
// (intake.PullRequestReview.LegionHead), and workflow's namingTheReviewRound reads a deployment
// review step's recorded commit through it before calling CommitSentence, so every commit either
// form writes is one Split reads back.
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

// FooterMarker opens the Legion footer, the JSON object a Legion role ends a pull-request review
// with, and FooterEnd closes it. footerLine writes the footer between them, and intake reads the
// last footer of a review's body from its last FooterMarker to the next FooterEnd
// (intake.PullRequestReview's LegionSession, LegionHead and LegionEntry): this is the one
// definition of both.
const (
	FooterMarker = "<!-- legion:"
	FooterEnd    = "-->"
)

// footer is the Legion footer a reviewer ends a deciding review with, in the field order its
// readers expect: intake reads session, head and entry off it (intake.PullRequestReview's
// LegionSession, LegionHead and LegionEntry), and the entry is a JSON string of digits.
type footer struct {
	Session string `json:"session"`
	Phase   string `json:"phase"`
	Head    string `json:"head"`
	Entry   string `json:"entry,omitempty"`
}

// Linked is a pull request a reviewer's task names beside its own, one its issue links: Name as
// the task names it, owner/name#number, and Head, the head the record holds for it. Contract gives
// the reviewer a footer for each, since the round decides a review of a linked pull request only
// where its footer names that pull request's head (workflow's refusesRound).
type Linked struct {
	Name string
	Head string
}

// Contract is the paragraph each prompt of the reviewer carries (supervise's Delivery.message,
// before a task's round sentences) and each message the daemon holds for it ends with (the
// daemon's deliverHeld): what decides a round, the order of a round it decides, and a footer for
// each pull request the round names, whose session and head decide its review. Each footer is
// filled in with session, the reviewer claim's session, and entry, its round's entry (0 for none,
// which leaves the field out): the task's own pull request's with head, the head the reviewer's
// process was launched at (a full commit or ""), and the footer of each of linked with that pull
// request's head, where the record holds a full commit for it. A value it is not given stands as a
// placeholder that the paragraph names.
//
// Only a move of the own pull request's head ends the reviewer's turn undecided: the daemon starts
// the reviewer again at that head alone (supervise's reviewHeadHolds), and its first prompt there
// carries this paragraph for the new head (supervise's leftReviewHead and launchedAtAnotherHead).
// A linked pull request's head can move during the round with no new process, so the paragraph
// says to review the head it then has and to write that head into its footer: the round takes a
// review only where its footer names the pull request's head when the review reaches the daemon.
// A role's own text can replace the reviewer's, so the daemon's prompt, not the role's text,
// carries what the daemon reads.
//
// comment is the project's `review_on_github: comment` (config's Project.CommentReviews): its
// reviewer submits each review as a `COMMENT`, which decides nothing, and its completion's verdict,
// at the head it names, decides the round (workflow's Config.CommentReviews). The paragraph then
// says so, and asks for each footer still, which names whose review it is and the head it read.
func Contract(session, head string, entry int64, linked []Linked, comment bool) string {
	read := "the head you read"
	if head != "" {
		read = "`" + head + "`"
	}
	reviews, own, ofOwn := "the review", "the pull request's", ""
	if len(linked) > 0 {
		reviews, own, ofOwn = "the review of each pull request your task names", "your own pull request's", " of your own pull request"
	}
	rules := "\n\nOnly an `APPROVE` or a `REQUEST_CHANGES` review decides your round: a `COMMENT` decides nothing. " +
		"In a round you decide, write your `review` handoff with " + read + " as its head, then submit " + reviews + ", then call `handoff_complete`. "
	which := "which head and round it decides"
	if comment {
		rules = "\n\nSubmit each review as a `COMMENT`, which decides nothing: the verdict of your `handoff_complete` decides your round. " +
			"In a round you decide, write your `review` handoff with " + read + " as its head, then submit " + reviews + ", then call `handoff_complete` with your verdict and `commit` set to " + read + ". "
		which = "which head it read"
	}
	text := rules +
		"Where " + own + " head is no longer " + read + ", end the turn with none of the three. " +
		"End the body of the review" + ofOwn + " with this line, which tells Legion whose review it is and " + which + ": " +
		footerLine(session, head, entry) + "."
	unread := head == ""
	for _, pr := range linked {
		at := pr.Head
		if !IsHead(at) {
			at, unread = "", true
		}
		text += " End the body of the review of " + pr.Name + " with this line: " + footerLine(session, at, entry) + "."
	}
	if len(linked) > 0 {
		text += " Legion does not start your process again when the head of a linked pull request moves. " +
			"Where that head is no longer the one its line names, review the head it has now, and put that head's full 40-character SHA in its line in place of the named one"
		if comment {
			text += "."
		} else {
			text += ": Legion takes a review only where its line names the head of its pull request when the review reaches Legion."
		}
	}
	if session == "" {
		text += " Put your session's id in place of `<session>`."
	}
	if unread {
		text += " Put the full 40-character SHA of the head you read in place of `<head>`."
	}
	return text + " Where Legion starts your process again at another head" + ofOwn + ", the line it gives you then names that head."
}

// footerLine is the Legion footer filled in with session, head and entry, in backticks, with
// `<session>` and `<head>` in place of a session or a head it is not given (Contract).
func footerLine(session, head string, entry int64) string {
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
	return "`" + FooterMarker + " " + strings.TrimSpace(line.String()) + " " + FooterEnd + "`"
}

// MovedHeadFix is the clause that ends the failure of a reviewer's launch refused, past the bound
// of its wait, because GitHub answers the pull request its architect assigned at another head than
// the one assigned (the daemon's readReviewBase): the head GitHub answers is the architect's to
// assign (assign_review), and the route that records that assignment (api's reviewAssign) retries
// the failed reviewer. It is text for the architect alone: the route reads which failure that is
// off the claim's cause (supervise.CauseAssignedHeadMoved), never off this clause, which any
// launch error can quote.
const MovedHeadFix = "its architect assigns the head GitHub answers (assign_review), which retries the reviewer's claim"
