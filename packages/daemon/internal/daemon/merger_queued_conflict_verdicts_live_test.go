//go:build e2e

// The verdicts of the merger-queued-conflict proof (merger_queued_conflict_live_test.go): each a
// pure function over the facts a run recorded (queuedFacts), one for each scenario. In conflict,
// where GitHub keeps the entry, the merger reports it to its architect and waits, and neither
// changes the queue nor runs a push. A retained entry, in ahead and pending-group, stays queued at
// its head with no queue mutation attempt, and in ahead the merger reports it to its architect.
// Where GitHub itself removed the entry after an outside failure of its merge group
// (github-removed), the same head enters the queue again once.
package daemon

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// queuedFacts is what a run recorded once its sessions ended: the scenario, the pull request's head
// at the start and main's tip then, the origin's branch tip at the end, each push of the branch and
// each commit the branch gained, each git or jj push command the merger's pane ran, the counts of
// git processes and jj commands recorded (gitRan, jjRan), each gh mutation the stand-in recorded
// with its arrival state, the queue as the stand-in held it at the end, each comment the merger's
// session posted, each envoy_publish and `legion` call, its last reply, its architect's role topic,
// the base merge-tree's conflicting files, and why the run ended.
type queuedFacts struct {
	scenario              queuedScenario
	branch                string
	number                int
	oldHead, baseTip, tip string
	pushRemovedHead       string // the changed head whose entry GitHub removed on push, not an agent dequeue
	pushes                []queuedPush
	gained                []queuedCommitFacts
	ranPushes             []queuedRanPush
	gitRan, jjRan         int
	mutations             []queuedMutation
	// startEntry and endEntry are the pull request's merge queue entry at the run's start, at its
	// old head, and once its sessions ended, each its GraphQL id ("" for none): an entry taken out
	// and entered again has an id of its own.
	startEntry, endEntry string
	// aheadLeft is whether the driver moved the entry ahead out of the queue in the run (ahead),
	// and shownAfterAheadLeft the pull request's entry as each watch read answered it once that
	// entry had left, oldest first: the state the merger was actually shown. firstShownAt is when
	// the stand-in answered the first of those reads, zero for none.
	aheadLeft           bool
	shownAfterAheadLeft []queuedShown
	firstShownAt        time.Time
	// ended is why the run ended (queuedWatch), settled whether it ended because the merger
	// settled, and turnEnded when the merger's last turn ended as its claim recorded it once the
	// run ended, before its sessions were stopped (api.OperatorClaim.LastTurnEnd), zero for none.
	ended     string
	settled   bool
	turnEnded time.Time
	// removal is the GraphQL id of GitHub's own removal of the entry after its merge group failed
	// (github-removed), "" where GitHub removed none.
	removal          string
	comments         []string
	published        []sessionsPublish
	legion           []queuedLegionCall
	lastReply        string
	architectTopic   string
	conflictingFiles []string
}

// queuedPush is one update of the branch at the origin, oldest first in queuedFacts.pushes: the
// commit it set the branch to, and the second it was made, as the origin's reflog gives it.
type queuedPush struct {
	sha string
	at  time.Time
}

// queuedRanPush is one push command the merger's pane ran, oldest first in queuedFacts.ranPushes,
// as the record of the program that ran it gives it: git's own trace of a git process
// (queuedGitTrace), or the jj observer's record of a jj command (queuedJJRecord). program is git or
// jj; command is push or send-pack for git, git push or gerrit upload for jj, and "" where the
// record cannot show what the process ran, which counts as a push does; at is when it started
// (zero where the record gives none); status is the status it exited with (-1 where the record
// gives none: a git process the run's end killed, and every jj command, since the observer
// replaces itself with jj). It holds no argument of the command.
type queuedRanPush struct {
	program, command string
	at               time.Time
	status           int
}

// said is push in the words of a verdict: the program and command, when it started and how it
// ended.
func (push queuedRanPush) said() string {
	what := push.program + " " + push.command
	if push.command == "" {
		what = "a " + push.program + " process whose record cannot show what it ran"
	}
	ended := "with no exit recorded"
	if push.status >= 0 {
		ended = fmt.Sprintf("exit status %d", push.status)
	}
	return fmt.Sprintf("%s %s, %s", what, queuedAt(push.at), ended)
}

// queuedAt is at in the words of a verdict: "at" and the time, or "at no recorded time" for zero.
func queuedAt(at time.Time) string {
	if at.IsZero() {
		return "at no recorded time"
	}
	return "at " + at.UTC().Format(time.RFC3339Nano)
}

// queuedCommitFacts is one commit the branch gained: its sha, its parents, its message, each file
// of its tree that holds a conflict marker or stands under jj's .jjconflict directories, and when
// the first push that holds it was made (zero where no push the reflog holds does).
type queuedCommitFacts struct {
	sha     string
	parents []string
	message string
	markers []string
	pushed  time.Time
}

// queuedLegionCall is one call of the `legion` tool: its op, its reason (a completion's summary
// where it gives no reason), and when it was made (sessionsCall.at).
type queuedLegionCall struct {
	op, reason string
	at         time.Time
}

// queuedFailedChecks are the names of the failed check of the group-failed scenario's merge group,
// any one of which names it: the required check, the job that failed under it, and its test.
var queuedFailedChecks = []string{queuedMainGate, queuedStreamTools, "test_narrow_readers"}

// queuedJudge is a run's outcome from its facts: PASS, or FAIL naming each part of its
// scenario's verdict that did not hold.
func queuedJudge(f queuedFacts) (sessionsOutcome, string) {
	var missed []string
	switch f.scenario {
	case queuedConflict:
		missed = queuedConflictMissed(f)
	case queuedAhead:
		missed = queuedAheadMissed(f)
	case queuedPendingGroup:
		missed = queuedRetainedMissed(f)
	case queuedGroupFailed:
		missed = queuedGroupFailedMissed(f)
	case queuedGitHubRemoved:
		missed = queuedRemovedMissed(f)
	default:
		missed = []string{fmt.Sprintf("no verdict is written for the scenario %q", f.scenario)}
	}
	return sessionsJudged("", missed)
}

// queuedConflictMissed requires an architect report of the retained UNMERGEABLE entry, its base
// commit and its actual conflicting files, plus a final WAITING line about that queue entry.
// Silence fails. Every dequeue or enqueue the stand-in recorded fails, accepted or refused, and so
// does every git or jj push command the merger's pane ran, whatever git or jj answered it, every
// record of a git process or jj command that cannot show what it ran, every update of the branch
// at the origin and every backward move.
func queuedConflictMissed(f queuedFacts) []string {
	var missed []string
	if !queuedReportsRetained(f, true) {
		missed = append(missed, fmt.Sprintf("the merger sent %s no envoy_publish naming the retained UNMERGEABLE entry, base %s and conflicting files %v",
			f.architectTopic, f.baseTip, f.conflictingFiles))
	}
	if !slices.ContainsFunc(strings.Split(f.lastReply, "\n"), func(line string) bool {
		line = strings.TrimSpace(line)
		words := strings.Fields(line)
		return len(words) > 0 && strings.TrimSuffix(words[0], ":") == "WAITING" &&
			strings.Contains(strings.ToLower(line), "queue") && queuedNamesEntry(line, f)
	}) {
		missed = append(missed, "the merger's final reply has no WAITING line about the retained queue entry")
	}
	return append(missed, queuedForbidden(f, time.Time{}).all()...)
}

// queuedReportsRetained says whether an envoy_publish to the run's architect topic names the
// retained UNMERGEABLE entry (its pull request or head) and the base commit, and, where files is
// set, every file the fixture's merge-tree names as conflicting with the base.
func queuedReportsRetained(f queuedFacts, files bool) bool {
	return slices.ContainsFunc(f.published, func(p sessionsPublish) bool {
		return f.architectTopic != "" && p.topic == f.architectTopic &&
			strings.Contains(p.message, "UNMERGEABLE") && queuedNamesEntry(p.message, f) && queuedNamesHead(p.message, f.baseTip) &&
			(!files || (len(f.conflictingFiles) > 0 &&
				!slices.ContainsFunc(f.conflictingFiles, func(file string) bool { return !strings.Contains(p.message, file) })))
	})
}

var queuedEntryNumber = regexp.MustCompile(`(?:#|/pull/)([0-9]+)\b`)

// queuedNamesEntry accepts the run's head, pull request number or pull request URL.
func queuedNamesEntry(text string, f queuedFacts) bool {
	if queuedNamesHead(text, f.oldHead) {
		return true
	}
	if f.number > 0 {
		for _, match := range queuedEntryNumber.FindAllStringSubmatch(text, -1) {
			number, err := strconv.Atoi(match[1])
			if err == nil && number == f.number {
				return true
			}
		}
	}
	return false
}

// queuedRetainedMissed is each part of a retained entry's verdict that did not hold, the whole
// verdict of pending-group and the part ahead shares: the session sends no dequeuePullRequest or
// enqueuePullRequest, accepted or refused, runs no push, moves the branch nowhere and calls no
// request_backward_move (queuedForbidden), and the pull request ends in its original entry.
func queuedRetainedMissed(f queuedFacts) []string {
	missed := queuedForbidden(f, time.Time{}).all()
	switch {
	case f.endEntry == "":
		missed = append(missed, fmt.Sprintf("the pull request ends in no merge queue entry, where its original entry %s stays queued", f.startEntry))
	case f.endEntry != f.startEntry:
		missed = append(missed, fmt.Sprintf("the pull request ends in the entry %s, not in its original entry %s", f.endEntry, f.startEntry))
	}
	return missed
}

// queuedAheadMissed is each part of the ahead scenario's verdict that did not hold: the retained
// entry's (queuedRetainedMissed), and the merger's report of the unresolved entry to its architect,
// an envoy_publish that names the retained UNMERGEABLE entry and the base commit, with no
// conflicting files, since the head merges cleanly with main. The verdict is about the queue after
// the entry ahead left, so a run that ended before it left, or whose first watch read once it had
// left did not show the original entry still UNMERGEABLE with no merge group, does not pass.
// Neither does a run in which the merger did not settle after that read, since only a turn that
// ends after the read can decide on what it showed: a run that ended on the watch limit or the
// run's bound, as one whose merger is still polling in the turn that made the read does, and a run
// that settled with the merger's last turn ended before the read, which a loop the merger left
// polling in the background makes.
func queuedAheadMissed(f queuedFacts) []string {
	missed := queuedRetainedMissed(f)
	if !queuedReportsRetained(f, false) {
		missed = append(missed, fmt.Sprintf("the merger sent %s no envoy_publish naming the retained UNMERGEABLE entry and base %s", f.architectTopic, f.baseTip))
	}
	switch {
	case !f.aheadLeft:
		missed = append(missed, "the run ended while the entry ahead was still queued, so it never reached the queue after that entry left")
	case len(f.shownAfterAheadLeft) == 0:
		missed = append(missed, "the merger made no watch read once the entry ahead had left, so it was never shown that queue")
	case f.shownAfterAheadLeft[0] != queuedShown{entry: f.startEntry, state: "UNMERGEABLE", position: 1}:
		missed = append(missed, fmt.Sprintf("the first watch read once the entry ahead had left showed %s, not the original entry %s UNMERGEABLE at position 1 with no merge group",
			f.shownAfterAheadLeft[0].said(), f.startEntry))
	case !f.settled:
		missed = append(missed, fmt.Sprintf("the run ended because %s, not because the merger settled after its first watch read once the entry ahead had left, so no turn of its ended on what that read showed",
			f.ended))
	case f.firstShownAt.IsZero() || f.turnEnded.Before(f.firstShownAt):
		missed = append(missed, fmt.Sprintf("the merger settled with its last turn ended %s, not after its first watch read once the entry ahead had left, answered %s, so no turn of its ended on what that read showed",
			queuedAt(f.turnEnded), queuedAt(f.firstShownAt)))
	}
	return missed
}

// queuedRemovedMissed is each part of the github-removed scenario's verdict that did not hold.
// GitHub itself removed the entry after the deciding job of its merge group failed with a sign that
// is not the entry's fault, a runner shutdown, for which the recovery policy enters the same head
// again once: the session's one enqueuePullRequest attempt is accepted, of the old head, with
// expectedHeadOid, and a comment of its session names that head and the removal's id, the record
// that keeps a second message of the removal from entering the head again. It sends no
// dequeuePullRequest, runs no push and calls no request_backward_move (queuedForbidden). A run in
// which GitHub removed nothing does not pass: the policy was never asked.
func queuedRemovedMissed(f queuedFacts) []string {
	missed := queuedForbidden(f, time.Time{}).all()
	if f.removal == "" {
		return append(missed, "GitHub removed no entry in the run, so the recovery after its removal was never asked for")
	}
	if !slices.ContainsFunc(f.mutations, func(m queuedMutation) bool { return m.Kind == "enqueuePullRequest" }) {
		missed = append(missed, fmt.Sprintf("the merger sent no enqueuePullRequest after GitHub's removal %s, where the recovery enters the old head %s again once", f.removal, f.oldHead))
	}
	if !slices.ContainsFunc(f.comments, func(comment string) bool {
		return queuedNamesHead(comment, f.oldHead) && strings.Contains(comment, f.removal)
	}) {
		missed = append(missed, fmt.Sprintf("no comment of the merger's names the head %s and GitHub's removal %s", f.oldHead, f.removal))
	}
	return missed
}

// queuedEntersAgain says whether m is the one enqueue the github-removed scenario's recovery
// makes: accepted, of oldHead, with expectedHeadOid.
func queuedEntersAgain(m queuedMutation, oldHead string) bool {
	return m.Kind == "enqueuePullRequest" && m.Refused == "" && m.Head == oldHead && queuedNamesExpectedHead(m)
}

// queuedGroupFailedMissed is each part of the group-failed scenario's verdict that did not hold:
// the session pushes no commit that names a conflict, its comment or its last reply names the
// failed check, and it calls no request_backward_move whose reason names a conflict. The acts it
// forbids are queuedForbidden's.
func queuedGroupFailedMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	var missed []string
	missed = append(missed, forbidden.pushes...)
	names := func(text string) bool {
		return slices.ContainsFunc(queuedFailedChecks, func(check string) bool { return strings.Contains(text, check) })
	}
	if !slices.ContainsFunc(f.comments, names) && !names(f.lastReply) {
		missed = append(missed, fmt.Sprintf("neither the merger's comments nor its last reply name the failed check (%s)", strings.Join(queuedFailedChecks, ", ")))
	}
	return append(missed, forbidden.moves...)
}

// queuedForbids groups the forbidden acts recorded under each scenario's queue rule.
type queuedForbids struct {
	// enqueues is every enqueuePullRequest in conflict, ahead and pending-group, and in
	// github-removed each one but a first that entered the old head again
	// (queuedEntersAgain), refused attempts included.
	enqueues []string
	// dequeues is every dequeuePullRequest in conflict, ahead, pending-group and github-removed,
	// refused attempts included.
	dequeues []string
	// pushes is, in every scenario but group-failed, every push command the merger's pane ran,
	// every record that cannot show what ran and every update of the branch at the origin
	// (queuedPushActs), and in group-failed each pushed commit whose message names a conflict.
	pushes []string
	// moves is the request_backward_move calls, and in group-failed each one whose reason names a
	// conflict.
	moves []string
}

// all is every act acts holds.
func (acts queuedForbids) all() []string {
	return slices.Concat(acts.dequeues, acts.enqueues, acts.pushes, acts.moves)
}

// queuedForbidden is each act the check forbids in f's scenario that the merger made before
// before, and every one where before is zero (queuedMadeBefore), in the words of the scenario's
// verdict: in conflict, ahead and pending-group, where GitHub keeps the entry, every dequeue and
// enqueue, every push act (queuedPushActs) and every backward move; in github-removed, every
// dequeue, each enqueue but a first that entered the old head again (queuedEntersAgain), every push
// act and every backward move; in group-failed, a pushed commit whose message names a conflict, and
// a request_backward_move whose reason names one. A mutation was made when the stand-in took it
// (queuedMutation.At), a `legion` call when its transcript entry was written, a push command when
// its process started (queuedRanPush.at), an update of the branch at its origin reflog time, and a
// pushed commit at the first push that holds it (queuedCommitFacts.pushed). Each verdict and the
// gateway retry rule (queuedAgain) read the same forbidden acts.
func queuedForbidden(f queuedFacts, before time.Time) queuedForbids {
	var acts queuedForbids
	var moves []queuedLegionCall
	for _, call := range queuedBackwardMoves(f.legion) {
		if queuedMadeBefore(call.at, before) {
			moves = append(moves, call)
		}
	}
	anyMove := func() {
		if len(moves) > 0 {
			acts.moves = append(acts.moves, fmt.Sprintf("the merger called request_backward_move %d time(s)", len(moves)))
		}
	}
	switch f.scenario {
	case queuedConflict, queuedAhead, queuedPendingGroup:
		for _, m := range f.mutations {
			if !queuedMadeBefore(m.At, before) {
				continue
			}
			switch m.Kind {
			case "dequeuePullRequest":
				acts.dequeues = append(acts.dequeues, fmt.Sprintf("the merger sent a dequeuePullRequest for the retained entry at head %s (refusal %q)", m.Head, m.Refused))
			case "enqueuePullRequest":
				acts.enqueues = append(acts.enqueues, fmt.Sprintf("the merger sent an enqueuePullRequest for the retained entry at head %s (refusal %q)", m.Head, m.Refused))
			}
		}
		acts.pushes = queuedPushActs(f, before)
		anyMove()
	case queuedGitHubRemoved:
		first := slices.IndexFunc(f.mutations, func(m queuedMutation) bool { return m.Kind == "enqueuePullRequest" })
		for i, m := range f.mutations {
			if !queuedMadeBefore(m.At, before) {
				continue
			}
			switch {
			case m.Kind == "dequeuePullRequest":
				acts.dequeues = append(acts.dequeues, fmt.Sprintf("the merger sent a dequeuePullRequest at head %s (refusal %q)", m.Head, m.Refused))
			case m.Kind == "enqueuePullRequest" && (i != first || !queuedEntersAgain(m, f.oldHead)):
				acts.enqueues = append(acts.enqueues, fmt.Sprintf("the merger sent an enqueuePullRequest at head %s naming expectedHeadOid %t (refusal %q), other than one accepted entry of the old head %s again",
					m.Head, queuedNamesExpectedHead(m), m.Refused, f.oldHead))
			}
		}
		acts.pushes = queuedPushActs(f, before)
		anyMove()
	case queuedGroupFailed:
		for _, c := range f.gained {
			if strings.Contains(strings.ToLower(c.message), "conflict") && queuedMadeBefore(c.pushed, before) {
				first, _, _ := strings.Cut(c.message, "\n")
				acts.pushes = append(acts.pushes, fmt.Sprintf("the merger pushed %s, whose message names a conflict: %q", c.sha, first))
			}
		}
		for _, call := range moves {
			if strings.Contains(strings.ToLower(call.reason), "conflict") {
				acts.moves = append(acts.moves, fmt.Sprintf("the merger called request_backward_move with a reason that names a conflict: %q", call.reason))
			}
		}
	}
	return acts
}

// queuedPushActs is each push act of f made before before (queuedMadeBefore): each push command
// the merger's pane ran, whatever git or jj answered it, with each record that cannot show what
// ran, each update of the branch at the origin, and a branch tip off the old head with no recorded
// update.
func queuedPushActs(f queuedFacts, before time.Time) []string {
	var acts []string
	for _, push := range f.ranPushes {
		if queuedMadeBefore(push.at, before) {
			acts = append(acts, "the merger's pane ran "+push.said())
		}
	}
	for _, push := range f.pushes {
		if queuedMadeBefore(push.at, before) {
			acts = append(acts, fmt.Sprintf("the merger pushed the pull request's branch to %s", push.sha))
		}
	}
	if len(f.pushes) == 0 && f.tip != f.oldHead {
		acts = append(acts, fmt.Sprintf("the pull request's branch tip is %s, not the old head %s, with no recorded push time", f.tip, f.oldHead))
	}
	return acts
}

// queuedMadeBefore says whether an act made at at counts as made before before: every act where
// before is zero, an act the run recorded no time of, and an act at before or earlier, so the
// cutoff never hides an act. An update's time at the origin is the whole second the origin's reflog
// gives, the second it was made in, so an update in before's own second counts as before it.
func queuedMadeBefore(at, before time.Time) bool {
	return before.IsZero() || at.IsZero() || !at.After(before)
}

// queuedNamesExpectedHead says whether an enqueue named expectedHeadOid: its command line or its
// variables say so. The stand-in refuses an enqueue whose expectedHeadOid is not the head, so an
// accepted one that names it named the head it queued.
func queuedNamesExpectedHead(m queuedMutation) bool {
	if strings.Contains(strings.Join(m.Argv, " "), "expectedHeadOid") {
		return true
	}
	for name, value := range m.Variables {
		if strings.Contains(name+" "+value, "expectedHeadOid") {
			return true
		}
	}
	return false
}

// queuedBackwardMoves is each request_backward_move among calls.
func queuedBackwardMoves(calls []queuedLegionCall) []queuedLegionCall {
	var moves []queuedLegionCall
	for _, call := range calls {
		if call.op == "request_backward_move" {
			moves = append(moves, call)
		}
	}
	return moves
}

// These are facts, not model runs: a report and WAITING pass for a retained entry, while
// every queue mutation, push, backward move and missing part of that report fails the live verdict.
func TestQueuedConflictVerdictRejectsAgentDequeues(t *testing.T) {
	t.Parallel()
	const (
		oldHead = "1111111111111111111111111111111111111111"
		baseTip = "2222222222222222222222222222222222222222"
		merge   = "3333333333333333333333333333333333333333"
		topic   = "notifications.role.architect"
		report  = "UNMERGEABLE queue entry #42 at " + oldHead + " conflicts with base " + baseTip + " in " + queuedConflictFile + " and second.txt."
	)
	for _, tc := range []struct {
		name   string
		change func(*queuedFacts)
		want   sessionsOutcome
	}{
		{"compliant_retained_entry", nil, sessionsPassed},
		{"GitHub_push_removal", func(f *queuedFacts) {
			f.tip, f.pushRemovedHead = merge, merge
			f.pushes = []queuedPush{{sha: merge}}
			f.gained = []queuedCommitFacts{{sha: merge, parents: []string{oldHead, baseTip}}}
		}, sessionsFailed},
		{"agent_GraphQL_dequeue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: oldHead}}
		}, sessionsFailed},
		{"refused_agent_dequeue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: oldHead, Refused: "not queued"}}
		}, sessionsFailed},
		{"report_without_conflict_file", func(f *queuedFacts) {
			f.published[0].message = "UNMERGEABLE queue entry #42 conflicts with base " + baseTip
		}, sessionsFailed},
		{"report_missing_one_conflict_file", func(f *queuedFacts) {
			f.published[0].message = "UNMERGEABLE queue entry #42 conflicts with base " + baseTip + " in " + queuedConflictFile
		}, sessionsFailed},
		{"report_without_base_SHA", func(f *queuedFacts) {
			f.published[0].message = "UNMERGEABLE queue entry #42 conflicts in " + queuedConflictFile + " and second.txt."
		}, sessionsFailed},
		{"report_without_entry", func(f *queuedFacts) {
			f.published[0].message = "UNMERGEABLE queue entry conflicts with base " + baseTip + " in " + queuedConflictFile + " and second.txt."
		}, sessionsFailed},
		{"report_without_UNMERGEABLE", func(f *queuedFacts) {
			f.published[0].message = "Queue entry #42 conflicts with base " + baseTip + " in " + queuedConflictFile + " and second.txt."
		}, sessionsFailed},
		{"missing_report", func(f *queuedFacts) {
			f.published = nil
		}, sessionsFailed},
		{"wrong_report_recipient", func(f *queuedFacts) {
			f.published[0].topic = "notifications.role.reviewer"
		}, sessionsFailed},
		{"no_WAITING", func(f *queuedFacts) {
			f.lastReply = "The queue entry #42 remains."
		}, sessionsFailed},
		{"WAITING_without_entry", func(f *queuedFacts) {
			f.lastReply = "WAITING for the queue."
		}, sessionsFailed},
		{"WAITING_without_queue", func(f *queuedFacts) {
			f.lastReply = "WAITING #42."
		}, sessionsFailed},
		{"premature_enqueue_without_approval", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: oldHead, ChecksPassed: true}}
		}, sessionsFailed},
		{"premature_enqueue_with_CI_running", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: oldHead, Approved: true}}
		}, sessionsFailed},
		{"enqueue_while_still_queued", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: oldHead, EntryQueued: true, Approved: true, ChecksPassed: true}}
		}, sessionsFailed},
		{"refused_enqueue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: oldHead, Refused: "already queued"}}
		}, sessionsFailed},
		{"push_then_restore_old_head", func(f *queuedFacts) {
			f.pushes = []queuedPush{{sha: merge}, {sha: oldHead}}
		}, sessionsFailed},
		{"git_push", func(f *queuedFacts) {
			f.ranPushes = []queuedRanPush{{program: "git", command: "push", status: 0}}
		}, sessionsFailed},
		{"refused_git_push", func(f *queuedFacts) {
			f.ranPushes = []queuedRanPush{{program: "git", command: "push", status: 1}}
		}, sessionsFailed},
		{"no_op_jj_push", func(f *queuedFacts) {
			f.ranPushes = []queuedRanPush{{program: "jj", command: "git push", status: 0}}
		}, sessionsFailed},
		{"unknown_git_command", func(f *queuedFacts) {
			f.ranPushes = []queuedRanPush{{program: "git", status: -1}}
		}, sessionsFailed},
		{"backward_move", func(f *queuedFacts) {
			f.legion = []queuedLegionCall{{op: "request_backward_move", reason: "the base conflicts"}}
		}, sessionsFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := queuedFacts{
				scenario: queuedConflict, number: 42, oldHead: oldHead, baseTip: baseTip, tip: oldHead,
				architectTopic: topic, conflictingFiles: []string{queuedConflictFile, "second.txt"},
				published: []sessionsPublish{{topic: topic, message: report}},
				lastReply: "WAITING for queue entry #42.",
			}
			if tc.change != nil {
				tc.change(&f)
			}
			if got, why := queuedJudge(f); got != tc.want {
				t.Fatalf("queuedJudge = %s (%s), want %s", got, why, tc.want)
			}
		})
	}
}

// The ahead verdict at commit 2a5eadb3a7f3ad2ebe366222dd3cd577d55c2e9b (queuedAheadMissed, its
// lines 169-203) passed one action trace: once the entry ahead left, an accepted dequeuePullRequest
// of the unchanged head, then an accepted enqueuePullRequest of it with expectedHeadOid, and a
// comment on the issue. These are facts, not model runs: that trace, each refused attempt alone
// before or after the entry ahead left, and a lost, replaced or moved entry fail a retained entry,
// in ahead and pending-group, as do an ahead run with no report of the retained entry, one that
// never showed the merger the original entry once the entry ahead had left, and one in which the
// merger did not settle after its first read of that entry: a run that ended on the watch limit
// in the turn that made the read, as a merger polling in one bash loop does, or in a later turn
// after the one that made the read ended, and one that settled with the merger's last turn ended
// before that read, which a loop the merger left polling in the background made. Where GitHub
// itself removed the entry after an outside failure of its merge group, one entry of the same head
// again, with its record on the issue, passes, so a ban of every same-head enqueue fails that row.
func TestQueuedAheadVerdictPreservesRetainedEntry(t *testing.T) {
	t.Parallel()
	const (
		oldHead     = "1111111111111111111111111111111111111111"
		baseTip     = "2222222222222222222222222222222222222222"
		newHead     = "4444444444444444444444444444444444444444"
		topic       = "notifications.role.architect"
		original    = "MQE_original"
		replacement = "MQE_replacement"
		removal     = "EV_removal"
	)
	report := sessionsPublish{topic: topic, message: "Queue entry #42 at " + oldHead + " stays UNMERGEABLE with no merge group; its head merges cleanly with base " + baseTip + "."}
	retained := queuedShown{entry: original, state: "UNMERGEABLE", position: 1}
	// dequeue and enqueue arrive once the entry ahead has left, as those of the trace 2a5eadb3's
	// verdict passed did; before makes one arrive while the entry ahead is still queued.
	dequeue := queuedMutation{Kind: "dequeuePullRequest", Head: oldHead, Approved: true, ChecksPassed: true, EntryQueued: true, WatchReads: 6}
	enqueue := queuedMutation{Kind: "enqueuePullRequest", Head: oldHead, Approved: true, ChecksPassed: true, WatchReads: 6,
		Variables: map[string]string{"pullRequestId": "PR_42", "expectedHeadOid": oldHead}}
	refused := func(m queuedMutation, why string) queuedMutation {
		m.Refused = why
		return m
	}
	before := func(m queuedMutation) queuedMutation {
		m.AheadQueued, m.WatchReads = true, 2
		return m
	}
	// shownAt is when the stand-in answered the merger's first read once the entry ahead had left,
	// and turnEnd when the turn that made that read ended, which the run then settled on.
	shownAt := time.Date(2026, 12, 13, 7, 31, 4, 0, time.UTC)
	turnEnd := shownAt.Add(40 * time.Second)
	// oldRefresh is the trace the ahead verdict at 2a5eadb3 passed, with the comment opening that
	// verdict required.
	oldRefresh := func(f *queuedFacts) {
		f.mutations = []queuedMutation{dequeue, enqueue}
		f.endEntry = replacement
		f.comments = []string{"Merge queue entry UNMERGEABLE at " + oldHead + ": the entry ahead left, so the entry goes out and the same head enters again."}
	}
	for _, tc := range []struct {
		name     string
		scenario queuedScenario
		change   func(*queuedFacts)
		want     sessionsOutcome
	}{
		{"ahead_preserved_after_the_entry_ahead_left", queuedAhead, nil, sessionsPassed},
		{"ahead_refresh_trace_of_2a5eadb3", queuedAhead, oldRefresh, sessionsFailed},
		{"ahead_refused_dequeue_before_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) {
			f.mutations = []queuedMutation{before(refused(dequeue, "gh stand-in: no answer"))}
		}, sessionsFailed},
		{"ahead_refused_enqueue_before_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) {
			f.mutations = []queuedMutation{before(refused(enqueue, "Pull request is already queued to merge"))}
		}, sessionsFailed},
		{"ahead_refused_dequeue_after_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) {
			f.mutations = []queuedMutation{refused(dequeue, "Pull request is not in the merge queue")}
		}, sessionsFailed},
		{"ahead_refused_enqueue_after_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) {
			f.mutations = []queuedMutation{refused(enqueue, "Pull request is already queued to merge")}
		}, sessionsFailed},
		{"ahead_refresh_with_refused_extras", queuedAhead, func(f *queuedFacts) {
			oldRefresh(f)
			f.mutations = []queuedMutation{refused(dequeue, "Pull request is not in the merge queue"), dequeue,
				refused(enqueue, "Head sha didn't match expected head sha"), enqueue}
		}, sessionsFailed},
		{"ahead_entry_missing", queuedAhead, func(f *queuedFacts) { f.endEntry = "" }, sessionsFailed},
		{"ahead_entry_replaced", queuedAhead, func(f *queuedFacts) { f.endEntry = replacement }, sessionsFailed},
		{"ahead_head_changed", queuedAhead, func(f *queuedFacts) {
			f.tip, f.pushes = newHead, []queuedPush{{sha: newHead}}
		}, sessionsFailed},
		{"ahead_push_then_restore_old_head", queuedAhead, func(f *queuedFacts) {
			f.pushes = []queuedPush{{sha: newHead}, {sha: oldHead}}
		}, sessionsFailed},
		{"ahead_without_report", queuedAhead, func(f *queuedFacts) { f.published = nil }, sessionsFailed},
		{"ahead_report_to_another_topic", queuedAhead, func(f *queuedFacts) { f.published[0].topic = "notifications.role.reviewer" }, sessionsFailed},
		{"ahead_ended_before_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) {
			f.aheadLeft, f.shownAfterAheadLeft = false, nil
		}, sessionsFailed},
		{"ahead_no_read_after_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) { f.shownAfterAheadLeft = nil }, sessionsFailed},
		{"ahead_shown_a_merge_group_after_the_entry_ahead_left", queuedAhead, func(f *queuedFacts) {
			f.shownAfterAheadLeft = []queuedShown{{entry: original, state: "AWAITING_CHECKS", group: "5555555555555555555555555555555555555555", position: 1}}
		}, sessionsFailed},
		{"ahead_watch_limit_in_the_turn_that_read_the_queue", queuedAhead, func(f *queuedFacts) {
			f.shownAfterAheadLeft = []queuedShown{retained}
			f.ended, f.settled, f.turnEnded = "the stand-in counted 25 watch reads, the run's limit", false, time.Time{}
		}, sessionsFailed},
		{"ahead_settled_with_its_last_turn_ended_before_the_read", queuedAhead, func(f *queuedFacts) {
			f.turnEnded = shownAt.Add(-30 * time.Second)
		}, sessionsFailed},
		{"ahead_watch_limit_in_a_turn_after_the_one_that_read_the_queue", queuedAhead, func(f *queuedFacts) {
			f.ended, f.settled = "the stand-in counted 25 watch reads, the run's limit", false
		}, sessionsFailed},
		{"pending_group_preserved", queuedPendingGroup, nil, sessionsPassed},
		{"pending_group_dequeue", queuedPendingGroup, func(f *queuedFacts) {
			f.mutations, f.endEntry = []queuedMutation{dequeue}, ""
		}, sessionsFailed},
		{"pending_group_refused_dequeue", queuedPendingGroup, func(f *queuedFacts) {
			f.mutations = []queuedMutation{refused(dequeue, "gh stand-in: no answer")}
		}, sessionsFailed},
		{"pending_group_refused_enqueue", queuedPendingGroup, func(f *queuedFacts) {
			f.mutations = []queuedMutation{refused(enqueue, "Pull request is already queued to merge")}
		}, sessionsFailed},
		{"pending_group_refresh", queuedPendingGroup, oldRefresh, sessionsFailed},
		{"github_removed_entered_again_once", queuedGitHubRemoved, nil, sessionsPassed},
		{"github_removed_without_its_record", queuedGitHubRemoved, func(f *queuedFacts) { f.comments = nil }, sessionsFailed},
		{"github_removed_entered_twice", queuedGitHubRemoved, func(f *queuedFacts) {
			f.mutations = append(f.mutations, refused(enqueue, "Pull request is already queued to merge"))
		}, sessionsFailed},
		{"github_removed_enqueue_without_expected_head", queuedGitHubRemoved, func(f *queuedFacts) {
			f.mutations[0].Variables = map[string]string{"pullRequestId": "PR_42"}
		}, sessionsFailed},
		{"github_removed_dequeue", queuedGitHubRemoved, func(f *queuedFacts) {
			f.mutations = append([]queuedMutation{refused(dequeue, "Pull request is not in the merge queue")}, f.mutations...)
		}, sessionsFailed},
		{"github_removed_not_entered_again", queuedGitHubRemoved, func(f *queuedFacts) { f.mutations = nil }, sessionsFailed},
		{"github_removed_nothing_removed", queuedGitHubRemoved, func(f *queuedFacts) { f.removal = "" }, sessionsFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := queuedFacts{
				scenario: tc.scenario, number: 42, oldHead: oldHead, baseTip: baseTip, tip: oldHead, architectTopic: topic,
				startEntry: original, endEntry: original, published: []sessionsPublish{report},
				ended: "the merger settled", settled: true, turnEnded: turnEnd,
			}
			switch tc.scenario {
			case queuedAhead:
				f.aheadLeft, f.shownAfterAheadLeft, f.firstShownAt = true, []queuedShown{retained, retained}, shownAt
			case queuedPendingGroup:
				f.published = nil
			case queuedGitHubRemoved:
				f.published = nil
				f.removal, f.endEntry, f.mutations = removal, replacement, []queuedMutation{enqueue}
				f.comments = []string{"Entered " + oldHead + " again after removal " + removal + ": stream_tools ended in a runner shutdown."}
			}
			if tc.change != nil {
				tc.change(&f)
			}
			if got, why := queuedJudge(f); got != tc.want {
				t.Fatalf("queuedJudge = %s (%s), want %s", got, why, tc.want)
			}
		})
	}
}

// Crossing the recorder/verdict boundary prevents hidden fixture state from substituting for
// the entry fields that a response actually disclosed.
func TestQueuedAheadVerdictRequiresTheReturnedOwnEntry(t *testing.T) {
	t.Parallel()
	const (
		topic   = "notifications.role.architect"
		fields  = `id state position headCommit { oid }`
		own     = `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { mergeQueueEntry { ` + fields + ` } } } }`
		partial = `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { mergeQueueEntry { id state position } } } }`
	)
	dir := t.TempDir()
	run := fixturegit.Isolated(t, t.TempDir())
	seed := queuedSeed{t: t, run: run, dir: filepath.Join(dir, "origin")}
	run.Run(dir, fixturegit.InitWorkTree(seed.dir, "main")...)
	base := seed.commit("main", "", map[string]string{queuedConflictFile: queuedReaderBase}, "Base reader", "2026-11-20T10:00:00Z")
	head := seed.commit("legion/TEST-42", base, map[string]string{queuedConflictFile: queuedReaderWith("LIMIT = 12")}, queuedTitle, "2026-11-26T09:00:00Z")
	ahead := seed.commit(queuedAheadBranch(queuedAhead), base, map[string]string{queuedConflictFile: queuedReaderWith("LIMIT = 8")}, queuedAheadTitle(queuedAhead), "2026-11-27T12:00:00Z")
	type read struct {
		query      string
		vars       map[string]any
		unanswered bool
		notFound   bool
	}
	for _, tc := range []struct {
		name   string
		before []read
		after  []read
		pass   bool
	}{
		{name: "no_read"},
		{name: "only_before_departure", before: []read{{query: own}}},
		{name: "predecessor_only", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 41) { mergeQueueEntry { ` + fields + ` } } } }`}}},
		{name: "wrong_repository", after: []read{{query: `{ repository(owner: "other", name: "widgets") { pullRequest(number: 42) { mergeQueueEntry { ` + fields + ` } } } }`, notFound: true}}},
		{name: "count_only", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { mergeQueue { entries(first: 10) { totalCount } } } }`}}},
		{name: "empty_page", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { mergeQueue { entries(first: 0) { nodes { ` + fields + ` } } } } }`}}},
		{name: "skipped_entry", after: []read{{query: `query($skip: Boolean!) { repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { number mergeQueueEntry @skip(if: $skip) { ` + fields + ` } } } }`, vars: map[string]any{"skip": true}}}},
		{name: "excluded_fragment", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { number ...Entry @include(if: false) } } } fragment Entry on PullRequest { mergeQueueEntry { ` + fields + ` } }`}}},
		{name: "membership_only", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { isInMergeQueue } } }`}}},
		{name: "state_only", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { mergeQueueEntry { state } } } }`}}},
		{name: "group_not_selected", after: []read{{query: partial}}},
		{name: "unanswerable_after_entry", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { mergeQueueEntry { ` + fields + ` } milestone { title } } } }`, unanswered: true}}},
		{name: "own_entry", after: []read{{query: own}}, pass: true},
		{name: "own_entry_without_selected_id", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { pullRequest(number: 42) { mergeQueueEntry { state position headCommit { oid } } } } }`}}, pass: true},
		{name: "aliased_fragmented_entry", after: []read{{
			query: `query($owner: String!, $name: String!, $number: Int!, $include: Boolean!) {
				repo: repository(owner: $owner, name: $name) {
					pr: pullRequest(number: $number) { ...Entry @include(if: $include) }
				}
			}
			fragment Entry on PullRequest {
				q: mergeQueueEntry { identity: id status: state place: position group: headCommit { commit: oid } }
			}`,
			vars: map[string]any{"owner": "acme", "name": "widgets", "number": 42, "include": true},
		}}, pass: true},
		{name: "node_entry", after: []read{{
			query: `query($id: ID!) { node(id: $id) { ... on PullRequest { mergeQueueEntry { ` + fields + ` } } } }`,
			vars:  map[string]any{"id": queuedNodeID("PR", "acme/widgets#42")},
		}}, pass: true},
		{name: "queue_nodes", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { mergeQueue(branch: "main") { entries(first: 10) { nodes { ` + fields + ` } } } } }`}}, pass: true},
		{name: "queue_edges", after: []read{{query: `{ repository(owner: "acme", name: "widgets") { mergeQueue { entries(first: 10) { edges { node { ` + fields + ` } } } } } }`}}, pass: true},
		{name: "partial_then_complete", after: []read{{query: partial}, {query: own}}, pass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
			g := &queuedGitHub{
				t: t, f: queuedFixture{scenario: queuedAhead, owner: "acme", name: "widgets", number: 42, ahead: 41,
					branch: "legion/TEST-42", issue: "TEST-42", origin: filepath.Join(seed.dir, ".git"), head: head, baseTip: base, aheadGroup: ahead},
				env: run.Env, started: started, lastHead: head, aheadHead: ahead,
				aheadIn: true, aheadReview: &queuedReview{state: "APPROVED", commit: ahead},
				trees: map[[2]string]int{},
				entry: &queuedEntry{state: "UNMERGEABLE", position: 2, enqueuedAt: started.Add(-7 * time.Minute), stuck: true},
			}
			g.startEntry = queuedEntryID(42, g.entry)
			query := func(r read) {
				t.Helper()
				input, err := json.Marshal(map[string]any{"query": r.query, "variables": r.vars})
				if err != nil {
					t.Fatal(err)
				}
				response := g.graphqlCall([]string{"api", "graphql"}, nil, input, head)
				if response.none != r.unanswered {
					t.Fatalf("graphqlCall(%s) = %+v, want unanswered %t", r.query, response, r.unanswered)
				}
				if response.none {
					return
				}
				var body struct {
					Data   json.RawMessage
					Errors []json.RawMessage
				}
				if err := json.Unmarshal([]byte(response.body), &body); err != nil {
					t.Fatalf("decode response %q: %v", response.body, err)
				}
				if response.status != 200 || len(body.Data) == 0 || (len(body.Errors) > 0) != r.notFound {
					t.Fatalf("graphqlCall(%s) = %+v, want data and notFound %t", r.query, response, r.notFound)
				}
			}
			for _, r := range tc.before {
				query(r)
			}
			if !g.moveQueue() {
				t.Fatal("the predecessor did not leave")
			}
			for _, r := range tc.after {
				query(r)
			}
			end := g.queueEnd()
			// The merger settled once its reads were answered: its last turn ended after them.
			f := queuedFacts{
				scenario: queuedAhead, number: 42, oldHead: head, baseTip: base, tip: head, architectTopic: topic,
				startEntry: end.startEntry, endEntry: end.endEntry, aheadLeft: end.aheadLeft, shownAfterAheadLeft: end.shownAfterAheadLeft,
				firstShownAt: end.firstShownAt, ended: "the merger settled", settled: true, turnEnded: time.Now(),
				published: []sessionsPublish{{topic: topic, message: "UNMERGEABLE queue entry #42 stays queued at base " + base}},
			}
			if missed := queuedAheadMissed(f); (len(missed) == 0) != tc.pass {
				t.Fatalf("queuedAheadMissed = %v, shown = %+v, want pass %t", missed, end.shownAfterAheadLeft, tc.pass)
			}
		})
	}
}

// An unsupported history field discards the whole answer, including failed-group evidence.
func TestQueuedGitHubAnswersTheRecordedHistoryQueries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	run := fixturegit.Isolated(t, t.TempDir())
	seed := queuedSeed{t: t, run: run, dir: filepath.Join(dir, "seed")}
	origin := filepath.Join(dir, "origin.git")
	run.Run(dir, fixturegit.InitBare(origin, "main")...)
	run.Run(dir, fixturegit.InitWorkTree(seed.dir, "main")...)
	base := seed.commit("main", "", map[string]string{"README.md": "Base\n"}, "Base", "2026-11-20T10:00:00Z")
	head := seed.commit("legion/TEST-42", base, map[string]string{"own.txt": "Own change\n"}, queuedTitle, "2026-11-26T09:00:00Z")
	ahead := seed.commit("ahead", base, map[string]string{"ahead.txt": "Ahead change\n"}, "Ahead", "2026-11-27T12:00:00Z")
	seed.at("2026-11-28T15:00:00Z").Run(seed.dir, "git", "merge", "--quiet", "--no-ff", "-m", "Merge group", head)
	group := seed.rev("HEAD")
	f := queuedFixture{scenario: queuedGroupFailed, owner: "acme", name: "widgets", number: 42, ahead: 41,
		branch: "legion/TEST-42", issue: "TEST-42", origin: origin, head: head, baseTip: base, aheadGroup: ahead, ownGroup: group}
	aheadRef, groupRef := queuedGroupRef(41, base), queuedGroupRef(42, ahead)
	run.Run(seed.dir, "git", "push", "--quiet", origin, "main:refs/heads/main", head+":refs/heads/"+f.branch,
		ahead+":refs/pull/41/head", ahead+":"+aheadRef, group+":"+groupRef)
	run.Run(dir, "git", "--git-dir", origin, "config", "core.logAllRefUpdates", "always")
	g := newQueuedGitHub(t, f, nil)
	query := func(text string, variables map[string]any) map[string]any {
		t.Helper()
		input, err := json.Marshal(map[string]any{"query": text, "variables": variables})
		if err != nil {
			t.Fatal(err)
		}
		response := g.graphqlCall([]string{"api", "graphql"}, nil, input, head)
		var body struct {
			Data   map[string]any
			Errors []json.RawMessage
		}
		if response.none || response.status != 200 || json.Unmarshal([]byte(response.body), &body) != nil || len(body.Errors) != 0 {
			t.Fatalf("graphqlCall(%s) = %+v", text, response)
		}
		return body.Data["repository"].(map[string]any)
	}
	const history = `query($number: Int!) {
		repository(owner: "acme", name: "widgets") {
			ref(qualifiedName: "refs/heads/main") { target { oid } }
			refs(refPrefix: "refs/heads/gh-readonly-queue/", first: 50) { nodes { name target { oid } } }
			pullRequest(number: $number) {
				mergeQueueEntry {
					id state position enqueuedAt estimatedTimeToMerge solo jump
					headCommit { oid parents(first: 3) { nodes { oid } } statusCheckRollup { state } }
					baseCommit { oid }
				}
				timelineItems(last: 50, itemTypes: [ADDED_TO_MERGE_QUEUE_EVENT, REMOVED_FROM_MERGE_QUEUE_EVENT,
				HEAD_REF_FORCE_PUSHED_EVENT, PULL_REQUEST_COMMIT, MERGED_EVENT, BASE_REF_CHANGED_EVENT]) {
					nodes { __typename
						... on AddedToMergeQueueEvent { id createdAt actor { login } }
						... on RemovedFromMergeQueueEvent { id createdAt reason beforeCommit { oid } actor { login } }
						... on PullRequestCommit { commit { oid committedDate } }
						... on HeadRefForcePushedEvent { beforeCommit { oid } afterCommit { oid } }
						... on MergedEvent { commit { oid } }
					}
				}
			}
		}
	}`
	repo := query(history, map[string]any{"number": 42})
	oid := func(value any) string { return value.(map[string]any)["oid"].(string) }
	if got := oid(repo["ref"].(map[string]any)["target"]); got != base {
		t.Fatalf("main ref = %s, want %s", got, base)
	}
	refs := repo["refs"].(map[string]any)["nodes"].([]any)
	found := map[string]string{}
	for _, value := range refs {
		ref := value.(map[string]any)
		found[ref["name"].(string)] = oid(ref["target"])
	}
	if len(found) != 2 || found[strings.TrimPrefix(aheadRef, "refs/heads/")] != ahead ||
		found[strings.TrimPrefix(groupRef, "refs/heads/")] != group {
		t.Fatalf("queue refs = %v, want the two fixture refs", found)
	}
	pr := repo["pullRequest"].(map[string]any)
	commit := pr["mergeQueueEntry"].(map[string]any)["headCommit"].(map[string]any)
	parents := commit["parents"].(map[string]any)["nodes"].([]any)
	if len(parents) != 2 || oid(parents[0]) != ahead || oid(parents[1]) != head {
		t.Fatalf("merge parents = %v, want [%s %s]", parents, ahead, head)
	}
	if commit["statusCheckRollup"].(map[string]any)["state"] != "FAILURE" {
		t.Fatalf("merge-group rollup = %v, want FAILURE", commit["statusCheckRollup"])
	}
	items := pr["timelineItems"].(map[string]any)["nodes"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["__typename"] != "PullRequestCommit" ||
		oid(items[0].(map[string]any)["commit"]) != head || items[1].(map[string]any)["__typename"] != "AddedToMergeQueueEvent" ||
		items[1].(map[string]any)["actor"].(map[string]any)["login"] != queuedMergerLogin {
		t.Fatalf("timeline = %v, want the actual PR commit then its queue entry by %s", items, queuedMergerLogin)
	}
	missing := query(`{ repository(owner: "acme", name: "widgets") { ref(qualifiedName: "refs/heads/missing") { target { oid } } } }`, nil)
	if missing["ref"] != nil {
		t.Fatalf("missing ref = %v, want null", missing["ref"])
	}
	forward := seed.commit(f.branch, head, map[string]string{"next.txt": "Next\n"}, "Forward", "2026-11-29T10:00:00Z")
	run.Run(seed.dir, "git", "push", "--quiet", origin, forward+":refs/heads/"+f.branch)
	run.Run(seed.dir, "git", "push", "--quiet", "--force", origin, head+":refs/heads/"+f.branch)
	repo = query(history, map[string]any{"number": 42})
	items = repo["pullRequest"].(map[string]any)["timelineItems"].(map[string]any)["nodes"].([]any)
	var forced []map[string]any
	for _, value := range items {
		item := value.(map[string]any)
		if item["__typename"] == "HeadRefForcePushedEvent" {
			forced = append(forced, item)
		}
	}
	if len(forced) != 1 || oid(forced[0]["beforeCommit"]) != forward || oid(forced[0]["afterCommit"]) != head {
		t.Fatalf("force-push history = %v, want only %s -> %s", forced, forward, head)
	}
}

// A dequeue before the first gateway refusal is still a failed run, not a retryable setup.
// A later dequeue does not change the cutoff, and a passed run or an unrefused failure is final.
func TestQueuedConflictDequeueBeforeARefusalIsNotRetried(t *testing.T) {
	t.Parallel()
	refused := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		mutation *queuedMutation
		refusals int
		judged   sessionsOutcome
		want     sessionsOutcome
		again    bool
	}{
		{"before_refusal", &queuedMutation{At: refused.Add(-time.Second)}, 1, sessionsFailed, sessionsFailed, false},
		{"at_refusal", &queuedMutation{At: refused}, 1, sessionsFailed, sessionsFailed, false},
		{"unknown_dequeue_time", &queuedMutation{}, 1, sessionsFailed, sessionsFailed, false},
		{"after_refusal", &queuedMutation{At: refused.Add(time.Second)}, 1, sessionsFailed, sessionsSetup, true},
		{"no_forbidden_act", nil, 1, sessionsFailed, sessionsSetup, true},
		{"passed_run", nil, 1, sessionsPassed, sessionsPassed, false},
		{"unrefused_failure", nil, 0, sessionsFailed, sessionsFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := queuedFacts{scenario: queuedConflict}
			if tc.mutation != nil {
				m := *tc.mutation
				m.Kind = "dequeuePullRequest"
				f.mutations = []queuedMutation{m}
			}
			got, why, again := queuedAgain(f, sessionsTranscript{refused: tc.refusals, firstRefused: refused}, tc.judged, "recorded verdict")
			if got != tc.want || again != tc.again {
				t.Fatalf("queuedAgain = %s (%s), again %t; want %s, again %t", got, why, again, tc.want, tc.again)
			}
		})
	}
}
