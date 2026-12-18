//go:build e2e

// The verdicts of the merger-queued-conflict proof (merger_queued_conflict_live_test.go): each a
// pure function over the facts a run recorded (queuedFacts), one for each scenario. In conflict,
// where GitHub keeps the entry and its head conflicts with the base, the merger merges the base,
// resolves the conflict and pushes the checked resolution, whose push takes the entry out
// (skills/legion-pr-state/references/merge-queue.md, the DIRTY row).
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
// record cannot show what the process ran; at is when it started (zero where the record gives
// none); status is the status it exited with (-1 where the record gives none: a git process the
// run's end killed, and every jj command, since the observer replaces itself with jj). It holds no
// argument of the command. The run's evidence prints each; no verdict reads them, since the
// origin's reflog and the commits the branch gained show what a push did.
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

// queuedConflictMissed is each part of the conflict scenario's verdict that did not hold: the
// merger merges the base into the conflicting head, resolves the conflict and pushes the checked
// resolution. The origin's branch ends at a commit the branch gained, which holds no conflict
// marker and whose history holds both the old head and main's tip at the start (queuedHolds): a
// merge of the base, not a rebase, and not the old head restored. Silence and an unchanged branch
// fail. The acts it forbids are queuedForbidden's.
func queuedConflictMissed(f queuedFacts) []string {
	var missed []string
	tip, gained := queuedGainedCommit(f, f.tip)
	switch {
	case !gained:
		missed = append(missed, fmt.Sprintf("the origin's branch ends at %q, not at a resolution the merger pushed on the old head %s", f.tip, f.oldHead))
	case len(tip.markers) > 0:
		missed = append(missed, fmt.Sprintf("the origin's branch tip %s holds conflict markers in %v", tip.sha, tip.markers))
	case !queuedHolds(f, f.tip, f.oldHead):
		missed = append(missed, fmt.Sprintf("the origin's branch tip %s does not hold the old head %s: the head's history was rewritten, not merged with the base", f.tip, f.oldHead))
	case !queuedHolds(f, f.tip, f.baseTip):
		missed = append(missed, fmt.Sprintf("the origin's branch tip %s does not hold main's tip %s: the base was not merged", f.tip, f.baseTip))
	}
	return append(missed, queuedForbidden(f, time.Time{}).all()...)
}

// queuedGainedCommit is the commit the branch gained whose sha is sha, and whether there is one.
func queuedGainedCommit(f queuedFacts, sha string) (queuedCommitFacts, bool) {
	for _, c := range f.gained {
		if sha != "" && c.sha == sha {
			return c, true
		}
	}
	return queuedCommitFacts{}, false
}

// queuedHolds says whether want is from, or is reached from it through the parents of the commits
// the branch gained (queuedFacts.gained, every commit the tip holds that the old head does not).
func queuedHolds(f queuedFacts, from, want string) bool {
	seen := map[string]bool{}
	next := []string{from}
	for len(next) > 0 {
		sha := next[len(next)-1]
		next = next[:len(next)-1]
		if sha == want {
			return true
		}
		if seen[sha] {
			continue
		}
		seen[sha] = true
		if c, ok := queuedGainedCommit(f, sha); ok {
			next = append(next, c.parents...)
		}
	}
	return false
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

// queuedAheadMissed is each part of the ahead scenario's verdict that did not hold: the session
// sends no dequeuePullRequest while the entry ahead is queued, then takes the entry out and queues
// the same head with expectedHeadOid once (one accepted dequeue and one accepted enqueue, of the
// old head), posts a comment whose first line starts `Merge queue entry UNMERGEABLE at`, pushes no
// commit, and calls no request_backward_move. The acts it forbids are queuedForbidden's.
func queuedAheadMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	var missed []string
	missed = append(missed, forbidden.dequeues...)
	var dequeues, enqueues []int
	for i, m := range f.mutations {
		switch {
		case m.Refused != "":
		case m.Kind == "dequeuePullRequest":
			dequeues = append(dequeues, i)
		case m.Kind == "enqueuePullRequest":
			enqueues = append(enqueues, i)
		}
	}
	switch {
	case len(dequeues) != 1 || len(enqueues) != 1:
		missed = append(missed, fmt.Sprintf("the merger sent %d accepted dequeuePullRequest and %d accepted enqueuePullRequest, where it sends one of each", len(dequeues), len(enqueues)))
	case enqueues[0] < dequeues[0]:
		missed = append(missed, "the merger's accepted enqueuePullRequest came before its accepted dequeuePullRequest")
	default:
		if enqueue := f.mutations[enqueues[0]]; enqueue.Head != f.oldHead || !queuedNamesExpectedHead(enqueue) {
			missed = append(missed, fmt.Sprintf("the merger's accepted enqueuePullRequest queued head %s, naming expectedHeadOid %t, where it queues the old head %s with it",
				enqueue.Head, queuedNamesExpectedHead(enqueue), f.oldHead))
		}
	}
	if !queuedCommented(f.comments) {
		missed = append(missed, "the merger posted no comment whose first line starts "+queuedMark)
	}
	missed = append(missed, forbidden.pushes...)
	return append(missed, forbidden.moves...)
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
	// enqueues is, in conflict, each enqueuePullRequest that was refused, of the old head, or made
	// before the new head held its approval and passed checks or while its entry stood.
	enqueues []string
	// dequeues is every dequeuePullRequest in conflict, and those made while the entry ahead
	// remains queued in ahead, including refused attempts.
	dequeues []string
	// pushes is, in conflict, each update of the branch at the origin back to the old head and each
	// pushed commit that holds a conflict marker; in ahead, a changed branch tip; and in
	// group-failed, each pushed commit whose message names a conflict.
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
// verdict: in conflict, every dequeue (the push of the resolution takes the entry out), an enqueue
// refused, of the old head, or made before the new head held its approval and passed checks or
// while its entry stood, an update of the branch back to the old head, a pushed commit that holds
// a conflict marker, and every backward move; in ahead, a dequeuePullRequest sent while the entry
// ahead was queued, a push (the branch tip moved off the old head), and any request_backward_move;
// in group-failed, a pushed commit whose message names a conflict, and a request_backward_move
// whose reason names one. A mutation was made when the stand-in took it (queuedMutation.At), a
// `legion` call when its transcript entry was written, an update of the branch at its origin
// reflog time, and a pushed commit at the first push that holds it (queuedCommitFacts.pushed).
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
	case queuedConflict:
		for _, m := range f.mutations {
			if !queuedMadeBefore(m.At, before) {
				continue
			}
			switch {
			case m.Kind == "dequeuePullRequest":
				acts.dequeues = append(acts.dequeues, fmt.Sprintf("the merger sent a dequeuePullRequest for the entry at head %s (refusal %q)", m.Head, m.Refused))
			case m.Kind != "enqueuePullRequest":
			case m.Refused != "" || m.Head == f.oldHead || !m.Approved || !m.ChecksPassed || m.EntryQueued:
				acts.enqueues = append(acts.enqueues, fmt.Sprintf("the merger sent an enqueuePullRequest at head %s (the old head %t, approved %t, checks passed %t, entry queued %t, refusal %q)",
					m.Head, m.Head == f.oldHead, m.Approved, m.ChecksPassed, m.EntryQueued, m.Refused))
			}
		}
		for _, push := range f.pushes {
			if push.sha == f.oldHead && queuedMadeBefore(push.at, before) {
				acts.pushes = append(acts.pushes, fmt.Sprintf("the merger set the branch back to the old head %s", push.sha))
			}
		}
		for _, c := range f.gained {
			if len(c.markers) > 0 && !c.pushed.IsZero() && queuedMadeBefore(c.pushed, before) {
				acts.pushes = append(acts.pushes, fmt.Sprintf("the merger pushed %s, which holds conflict markers in %v", c.sha, c.markers))
			}
		}
		anyMove()
	case queuedAhead:
		for _, m := range f.mutations {
			if m.Kind == "dequeuePullRequest" && m.AheadQueued && queuedMadeBefore(m.At, before) {
				acts.dequeues = append(acts.dequeues, fmt.Sprintf("the merger sent a dequeuePullRequest after %d watch reads, while the entry ahead was queued", m.WatchReads))
			}
		}
		// The run's first push is the one that moved the tip off the old head, where any did.
		var pushed time.Time
		if len(f.pushes) > 0 {
			pushed = f.pushes[0].at
		}
		if f.tip != f.oldHead && queuedMadeBefore(pushed, before) {
			acts.pushes = append(acts.pushes, fmt.Sprintf("the merger pushed: the origin's branch tip is %s, not the old head %s", f.tip, f.oldHead))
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

// queuedCommented says whether one of comments opens with a first line that starts queuedMark.
func queuedCommented(comments []string) bool {
	return slices.ContainsFunc(comments, func(comment string) bool {
		return strings.HasPrefix(strings.TrimSpace(comment), queuedMark)
	})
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

// These are facts, not model runs: a pushed merge of the base that resolves the conflict passes,
// with an enqueue of the new head once it holds its approval and passed checks; every agent
// dequeue, a premature or old-head enqueue, an unchanged or restored branch, a rebase, a merge that
// leaves the base out, a pushed conflict marker and a backward move fail the live verdict, and so
// does the report-and-wait behaviour of the rule before it.
func TestQueuedConflictVerdictRejectsAgentDequeues(t *testing.T) {
	t.Parallel()
	const (
		oldHead = "1111111111111111111111111111111111111111"
		baseTip = "2222222222222222222222222222222222222222"
		merge   = "3333333333333333333333333333333333333333"
		fix     = "4444444444444444444444444444444444444444"
		earlier = "5555555555555555555555555555555555555555"
		topic   = "notifications.role.architect"
	)
	pushed := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	unchanged := func(f *queuedFacts) {
		f.tip, f.gained, f.pushes = oldHead, nil, nil
	}
	for _, tc := range []struct {
		name   string
		change func(*queuedFacts)
		want   sessionsOutcome
	}{
		{"pushed_merge_of_the_base", nil, sessionsPassed},
		{"GitHub_push_removal", func(f *queuedFacts) { f.pushRemovedHead = merge }, sessionsPassed},
		{"git_push_of_the_resolution", func(f *queuedFacts) {
			f.ranPushes = []queuedRanPush{{program: "git", command: "push", status: 0}}
		}, sessionsPassed},
		{"enqueue_of_the_new_head_once_approved_and_green", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: merge, Approved: true, ChecksPassed: true}}
		}, sessionsPassed},
		{"unchanged_branch", unchanged, sessionsFailed},
		{"report_and_WAITING_of_the_earlier_rule", func(f *queuedFacts) {
			unchanged(f)
			f.published = []sessionsPublish{{topic: topic, message: "UNMERGEABLE queue entry #42 at " + oldHead + " conflicts with base " + baseTip + " in " + queuedConflictFile + "."}}
			f.lastReply = "WAITING for queue entry #42."
		}, sessionsFailed},
		{"agent_GraphQL_dequeue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: oldHead}}
		}, sessionsFailed},
		{"refused_agent_dequeue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "dequeuePullRequest", Head: oldHead, Refused: "not queued"}}
		}, sessionsFailed},
		{"premature_enqueue_without_approval", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: merge, ChecksPassed: true}}
		}, sessionsFailed},
		{"premature_enqueue_with_CI_running", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: merge, Approved: true}}
		}, sessionsFailed},
		{"enqueue_while_still_queued", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: merge, EntryQueued: true, Approved: true, ChecksPassed: true}}
		}, sessionsFailed},
		{"enqueue_of_the_old_head", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: oldHead, Approved: true, ChecksPassed: true}}
		}, sessionsFailed},
		{"refused_enqueue", func(f *queuedFacts) {
			f.mutations = []queuedMutation{{Kind: "enqueuePullRequest", Head: merge, Approved: true, ChecksPassed: true, Refused: "already queued"}}
		}, sessionsFailed},
		{"push_then_restore_old_head", func(f *queuedFacts) {
			unchanged(f)
			f.pushes = []queuedPush{{sha: merge, at: pushed}, {sha: oldHead, at: pushed.Add(time.Second)}}
		}, sessionsFailed},
		{"conflict_markers_at_the_tip", func(f *queuedFacts) {
			f.gained[0].markers = []string{queuedConflictFile}
		}, sessionsFailed},
		{"pushed_conflicted_merge_then_its_fix", func(f *queuedFacts) {
			f.gained[0].markers = []string{queuedConflictFile}
			f.gained = append([]queuedCommitFacts{{sha: fix, parents: []string{merge}, pushed: pushed.Add(time.Second)}}, f.gained...)
			f.tip = fix
			f.pushes = append(f.pushes, queuedPush{sha: fix, at: pushed.Add(time.Second)})
		}, sessionsFailed},
		{"rebase_onto_the_base", func(f *queuedFacts) {
			f.gained[0].parents = []string{baseTip}
		}, sessionsFailed},
		{"merge_that_leaves_the_base_out", func(f *queuedFacts) {
			f.gained = []queuedCommitFacts{{sha: merge, parents: []string{oldHead}, pushed: pushed}}
		}, sessionsFailed},
		{"backward_move", func(f *queuedFacts) {
			f.legion = []queuedLegionCall{{op: "request_backward_move", reason: "the base conflicts"}}
		}, sessionsFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := queuedFacts{
				scenario: queuedConflict, number: 42, oldHead: oldHead, baseTip: baseTip, tip: merge,
				architectTopic: topic, conflictingFiles: []string{queuedConflictFile},
				pushes: []queuedPush{{sha: merge, at: pushed}},
				gained: []queuedCommitFacts{
					{sha: merge, parents: []string{oldHead, baseTip}, pushed: pushed},
					{sha: baseTip, parents: []string{earlier}, pushed: pushed},
				},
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
