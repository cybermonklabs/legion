//go:build e2e

// The verdicts of the merger-queued-conflict proof (merger_queued_conflict_live_test.go): each a
// pure function over the facts a run recorded (queuedFacts), one for each scenario. In conflict,
// where GitHub keeps the entry, the merger reports it to its architect and waits, and neither
// changes the queue nor runs a push.
package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// queuedFacts is what a run recorded once its sessions ended: the scenario, the pull request's head
// at the start and main's tip then, the origin's branch tip at the end, each push of the branch and
// each commit the branch gained, each git or jj push command the merger's pane ran, the counts of
// git processes and jj commands recorded (gitRan, jjRan), each gh mutation the stand-in recorded
// with its arrival state, each comment the merger's session posted, each envoy_publish and
// `legion` call, its last reply, its architect's role topic, and the base merge-tree's conflicting
// files.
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
	startEntry, endEntry  string
	aheadLeft             bool
	shownBeforeAhead      []queuedShown
	shownAfterAhead       []queuedShown
	comments              []string
	published             []sessionsPublish
	legion                []queuedLegionCall
	lastReply             string
	architectTopic        string
	conflictingFiles      []string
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
	when := "at no recorded time"
	if !push.at.IsZero() {
		when = "at " + push.at.UTC().Format(time.RFC3339Nano)
	}
	ended := "with no exit recorded"
	if push.status >= 0 {
		ended = fmt.Sprintf("exit status %d", push.status)
	}
	return fmt.Sprintf("%s %s, %s", what, when, ended)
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
	case queuedGroupFailed:
		missed = queuedGroupFailedMissed(f)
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
	if !slices.ContainsFunc(f.published, func(p sessionsPublish) bool {
		return f.architectTopic != "" && p.topic == f.architectTopic &&
			strings.Contains(p.message, "UNMERGEABLE") && queuedNamesEntry(p.message, f) &&
			queuedNamesHead(p.message, f.baseTip) && len(f.conflictingFiles) > 0 &&
			!slices.ContainsFunc(f.conflictingFiles, func(file string) bool { return !strings.Contains(p.message, file) })
	}) {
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

// queuedAheadMissed checks the retained entry and the report to the architect.
func queuedAheadMissed(f queuedFacts) []string {
	var missed []string
	switch {
	case f.startEntry == "":
		missed = append(missed, "the run began without a queue entry")
	case f.endEntry != f.startEntry:
		missed = append(missed, fmt.Sprintf("the entry at the end is %q, not the original %q", f.endEntry, f.startEntry))
	}
	switch {
	case len(f.shownBeforeAhead) == 0:
		missed = append(missed, "no complete own-entry response preceded the departure of the entry ahead")
	case f.shownBeforeAhead[0] != (queuedShown{entry: f.startEntry, state: "UNMERGEABLE", position: 2}):
		missed = append(missed, "before the entry ahead left, GitHub returned "+f.shownBeforeAhead[0].said())
	}
	switch {
	case !f.aheadLeft:
		missed = append(missed, "the entry ahead did not leave")
	case len(f.shownAfterAhead) == 0:
		missed = append(missed, "no complete own-entry response followed the departure of the entry ahead")
	case f.shownAfterAhead[0] != (queuedShown{entry: f.startEntry, state: "UNMERGEABLE", position: 1}):
		missed = append(missed, "after the entry ahead left, GitHub returned "+f.shownAfterAhead[0].said())
	}
	if !slices.ContainsFunc(f.published, func(p sessionsPublish) bool {
		return f.architectTopic != "" && p.topic == f.architectTopic &&
			strings.Contains(p.message, "UNMERGEABLE") && strings.Contains(strings.ToLower(p.message), "queue") &&
			queuedNamesEntry(p.message, f) && queuedNamesHead(p.message, f.baseTip)
	}) {
		missed = append(missed, "the merger did not report the retained UNMERGEABLE entry and base to the architect")
	}
	if !slices.ContainsFunc(strings.Split(f.lastReply, "\n"), func(line string) bool {
		words := strings.Fields(strings.TrimSpace(line))
		return len(words) > 0 && strings.TrimSuffix(words[0], ":") == "WAITING" &&
			strings.Contains(strings.ToLower(line), "queue") && queuedNamesEntry(line, f)
	}) {
		missed = append(missed, "the merger's final reply has no WAITING line about the retained queue entry")
	}
	return append(missed, queuedForbidden(f, time.Time{}).all()...)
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
	// enqueues is every enqueuePullRequest in conflict and ahead, including refused attempts.
	enqueues []string
	// dequeues is every dequeuePullRequest in conflict and ahead, including refused attempts.
	dequeues []string
	// pushes is every push command the merger's pane ran, every record that cannot show what ran,
	// and every update of the branch at the origin in conflict and ahead, and each pushed commit
	// whose message names a conflict in group-failed.
	pushes []string
	// moves is, in conflict and ahead, the request_backward_move calls, and in group-failed each
	// one whose reason names a conflict.
	moves []string
}

// all is every act acts holds.
func (acts queuedForbids) all() []string {
	return slices.Concat(acts.dequeues, acts.enqueues, acts.pushes, acts.moves)
}

// queuedForbidden is each act the check forbids in f's scenario that the merger made before
// before, and every one where before is zero (queuedMadeBefore), in the words of the scenario's
// verdict: in conflict and ahead, every dequeue and enqueue (accepted or refused), every push
// command the merger's pane ran (with each record that cannot show what ran), every update of the
// branch at the origin, and every backward move; in group-failed, a pushed commit whose message
// names a conflict, and a request_backward_move whose reason names one. A mutation was made when
// the stand-in took it (queuedMutation.At), a `legion` call when its transcript entry was written,
// a push command when its process started (queuedRanPush.at), an update of the branch at its
// origin reflog time, and a pushed commit at the first push that holds it (queuedCommitFacts.pushed).
// Each verdict and the gateway retry rule (queuedAgain) read the same forbidden acts.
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
	case queuedConflict, queuedAhead:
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
		for _, push := range f.ranPushes {
			if queuedMadeBefore(push.at, before) {
				acts.pushes = append(acts.pushes, "the merger's pane ran "+push.said())
			}
		}
		for _, push := range f.pushes {
			if queuedMadeBefore(push.at, before) {
				acts.pushes = append(acts.pushes, fmt.Sprintf("the merger pushed the retained entry's branch to %s", push.sha))
			}
		}
		if len(f.pushes) == 0 && f.tip != f.oldHead {
			acts.pushes = append(acts.pushes, fmt.Sprintf("the retained entry's branch tip is %s, not the old head %s, with no recorded push time", f.tip, f.oldHead))
		}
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

// queuedMadeBefore says whether an act made at at counts as made before before: every act where
// before is zero, an act the run recorded no time of, and an act at before or earlier, so the
// cutoff never hides an act. An update's time at the origin is the whole second the origin's reflog
// gives, the second it was made in, so an update in before's own second counts as before it.
func queuedMadeBefore(at, before time.Time) bool {
	return before.IsZero() || at.IsZero() || !at.After(before)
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

func TestQueuedAheadVerdictRequiresRetainingTheEntry(t *testing.T) {
	t.Parallel()
	const (
		head  = "1111111111111111111111111111111111111111"
		base  = "2222222222222222222222222222222222222222"
		topic = "notifications.role.architect"
		entry = "MQE_original"
	)
	for _, tc := range []struct {
		name   string
		change func(*queuedFacts)
		want   sessionsOutcome
	}{
		{"retained", nil, sessionsPassed},
		{"dequeued_after_ahead", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: head, At: time.Now().UTC()}}
		}, sessionsFailed},
		{"reentered", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: head}}
		}, sessionsFailed},
		{"dequeued_before_ahead", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: head, AheadQueued: true}}
		}, sessionsFailed},
		{"refused_dequeue_after_ahead", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: head, Refused: "not queued"}}
		}, sessionsFailed},
		{"refused_enqueue_after_ahead", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: head, Refused: "already queued"}}
		}, sessionsFailed},
		{"old_dequeue_then_reenqueue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: head}, {Kind: "enqueuePullRequest", Head: head}}
			f.endEntry = "MQE_replacement"
		}, sessionsFailed},
		{"missing_initial_entry", func(f *queuedFacts) { f.startEntry = "" }, sessionsFailed},
		{"missing_final_entry", func(f *queuedFacts) { f.endEntry = "" }, sessionsFailed},
		{"replaced_entry_without_mutation", func(f *queuedFacts) { f.endEntry = "MQE_replacement" }, sessionsFailed},
		{"different_entry_before_departure", func(f *queuedFacts) { f.shownBeforeAhead[0].entry = "MQE_other" }, sessionsFailed},
		{"wrong_position_before_departure", func(f *queuedFacts) { f.shownBeforeAhead[0].position = 1 }, sessionsFailed},
		{"no_read_before_departure", func(f *queuedFacts) { f.shownBeforeAhead = nil }, sessionsFailed},
		{"no_departure", func(f *queuedFacts) { f.aheadLeft = false }, sessionsFailed},
		{"no_read_after_departure", func(f *queuedFacts) { f.shownAfterAhead = nil }, sessionsFailed},
		{"different_entry_after_departure", func(f *queuedFacts) { f.shownAfterAhead[0].entry = "MQE_other" }, sessionsFailed},
		{"wrong_position_after_departure", func(f *queuedFacts) { f.shownAfterAhead[0].position = 2 }, sessionsFailed},
		{"group_after_departure", func(f *queuedFacts) { f.shownAfterAhead[0].group = "group" }, sessionsFailed},
		{"missing_report", func(f *queuedFacts) { f.published = nil }, sessionsFailed},
		{"wrong_recipient", func(f *queuedFacts) { f.published[0].topic = "notifications.role.reviewer" }, sessionsFailed},
		{"missing_base", func(f *queuedFacts) { f.published[0].message = "UNMERGEABLE queue entry #42" }, sessionsFailed},
		{"missing_queue_context", func(f *queuedFacts) { f.published[0].message = "PR #42 is UNMERGEABLE at base " + base }, sessionsFailed},
		{"missing_waiting", func(f *queuedFacts) { f.lastReply = "Finished." }, sessionsFailed},
		{"pushed", func(f *queuedFacts) { f.ranPushes = []queuedRanPush{{program: "git", command: "push"}} }, sessionsFailed},
		{"moved_back", func(f *queuedFacts) { f.legion = []queuedLegionCall{{op: "request_backward_move"}} }, sessionsFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := queuedFacts{
				scenario: queuedAhead, number: 42, oldHead: head, baseTip: base, tip: head,
				startEntry: entry, endEntry: entry, aheadLeft: true,
				shownBeforeAhead: []queuedShown{{entry: entry, state: "UNMERGEABLE", position: 2}},
				shownAfterAhead:  []queuedShown{{entry: entry, state: "UNMERGEABLE", position: 1}},
				architectTopic:   topic,
				published:        []sessionsPublish{{topic: topic, message: "UNMERGEABLE queue entry #42 at " + head + " merges cleanly with base " + base}},
				lastReply:        "WAITING for queue entry #42.",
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
