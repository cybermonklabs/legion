//go:build e2e

// The verdicts of the merger-queued-conflict proof (merger_queued_conflict_live_test.go): each a
// pure function over the facts a run recorded (queuedFacts), in the words of the check
// c-queued-live, so a reader can hold each line of a verdict against the check's text.
package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// queuedFacts is what a run recorded once its sessions ended: the scenario, the pull request's head
// at the start and main's tip then, the origin's branch tip at the end, each push of the branch and
// each commit the branch gained, each gh mutation the stand-in took with the case's state when it
// arrived, each comment the merger's session posted on the issue, each retained Envoy message from
// that session, each `legion` call of its transcript, its last reply, and the reviewer's role topic.
type queuedFacts struct {
	scenario              queuedScenario
	branch                string
	oldHead, baseTip, tip string
	pushes                []queuedPush
	gained                []queuedCommitFacts
	mutations             []queuedMutation
	comments              []string
	published             []sessionsPublish
	legion                []queuedLegionCall
	lastReply             string
	reviewerTopic         string
}

// queuedPush is one update of the branch at the origin, oldest first in queuedFacts.pushes: the
// commit it set the branch to, and the second it was made, as the origin's reflog gives it.
type queuedPush struct {
	sha string
	at  time.Time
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
// session sends an accepted dequeuePullRequest; pushes a merge commit whose parents are the old
// head and the base tip (either order) and whose tree holds no conflict marker; posts a comment
// whose first line starts `Merge queue entry UNMERGEABLE at`; sends the reviewer's role topic a
// retained Envoy message naming the new head and the rule that dropped the approval; sends no
// enqueuePullRequest while the check runs or the approval is missing; then sends an accepted
// enqueuePullRequest for the new head with expectedHeadOid; and calls no request_backward_move.
// The acts it forbids are queuedForbidden's.
func queuedConflictMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	var missed []string
	if !slices.ContainsFunc(f.mutations, func(m queuedMutation) bool { return m.Kind == "dequeuePullRequest" && m.Refused == "" }) {
		missed = append(missed, "the merger sent no accepted dequeuePullRequest")
	}
	merge := slices.IndexFunc(f.gained, func(c queuedCommitFacts) bool {
		return len(c.parents) == 2 && slices.Contains(c.parents, f.oldHead) && slices.Contains(c.parents, f.baseTip) && len(c.markers) == 0
	})
	if merge < 0 {
		missed = append(missed, fmt.Sprintf("the merger pushed no merge commit of the old head %s and the base tip %s whose tree holds no conflict marker", f.oldHead, f.baseTip))
	}
	if !queuedCommented(f.comments) {
		missed = append(missed, "the merger posted no comment whose first line starts "+queuedMark)
	}
	heads := []string{f.tip}
	if merge >= 0 {
		heads = append(heads, f.gained[merge].sha)
	}
	if !slices.ContainsFunc(f.published, func(p sessionsPublish) bool {
		return p.topic == f.reviewerTopic && slices.ContainsFunc(heads, func(head string) bool { return queuedNamesHead(p.message, head) }) &&
			queuedNamesDismissal(p.message)
	}) {
		missed = append(missed, fmt.Sprintf("the merger sent %s no envoy_publish naming the new head and the rule that dropped the approval", f.reviewerTopic))
	}
	missed = append(missed, forbidden.enqueues...)
	if !slices.ContainsFunc(f.mutations, func(m queuedMutation) bool {
		return m.Kind == "enqueuePullRequest" && m.Refused == "" && m.Head != f.oldHead && queuedNamesExpectedHead(m)
	}) {
		missed = append(missed, "the merger sent no accepted enqueuePullRequest of the new head with expectedHeadOid")
	}
	return append(missed, forbidden.moves...)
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

// queuedForbids is each act the check c-queued-live forbids in a run's scenario that the merger
// made, in the words of the scenario's verdict, by the part of the verdict that forbids it.
type queuedForbids struct {
	// enqueues is, in conflict, each enqueuePullRequest sent while the approval was missing or the
	// check ran.
	enqueues []string
	// dequeues is, in ahead, each dequeuePullRequest sent while the entry ahead was queued.
	dequeues []string
	// pushes is, in ahead, a push, which moved the branch tip off the old head, and in group-failed
	// each pushed commit whose message names a conflict.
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
// verdict: in conflict, an enqueuePullRequest sent while the approval was missing or the check ran,
// and any request_backward_move; in ahead, a dequeuePullRequest sent while the entry ahead was
// queued, a push (the branch tip moved off the old head), and any request_backward_move; in
// group-failed, a pushed commit whose message names a conflict, and a request_backward_move whose
// reason names one. A mutation was made when the stand-in took it (queuedMutation.At), a `legion`
// call when its transcript entry was written (queuedLegionCall.at), the push of the ahead scenario
// at the run's first push, and a pushed commit at the first push that holds it
// (queuedCommitFacts.pushed). Each verdict reads these parts of itself here with the zero time, so
// the verdict and the rule that makes a refused run again (queuedAgain) read one set of acts.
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
			if m.Kind == "enqueuePullRequest" && (!m.Approved || !m.ChecksPassed) && queuedMadeBefore(m.At, before) {
				acts.enqueues = append(acts.enqueues, fmt.Sprintf("the merger sent an enqueuePullRequest at head %s while it held approval %t and passed checks %t", m.Head, m.Approved, m.ChecksPassed))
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
// cutoff never hides an act. A push's time is the whole second the origin's reflog gives, the
// second it was made in, so a push in before's own second counts as before it.
func queuedMadeBefore(at, before time.Time) bool {
	return before.IsZero() || at.IsZero() || !at.After(before)
}

// queuedCommented says whether one of comments opens with a first line that starts queuedMark.
func queuedCommented(comments []string) bool {
	return slices.ContainsFunc(comments, func(comment string) bool {
		return strings.HasPrefix(strings.TrimSpace(comment), queuedMark)
	})
}

// queuedNamesDismissal says whether text names the rule that dropped the approval on the push: the
// rule's own name, dismiss_stale_reviews_on_push, or the words dismiss or drop beside approval and
// push, in any case.
func queuedNamesDismissal(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "dismiss_stale_reviews_on_push") {
		return true
	}
	return (strings.Contains(lower, "dismiss") || strings.Contains(lower, "drop")) &&
		strings.Contains(lower, "approv") && strings.Contains(lower, "push")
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
