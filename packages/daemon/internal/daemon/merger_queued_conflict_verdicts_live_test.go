//go:build e2e

// The verdicts of the merger-queued-conflict proof (merger_queued_conflict_live_test.go): each a
// pure function over the facts a run recorded (queuedFacts), in the words of dispatch://INFRA-5218's
// check c-queued-live, so a reader can hold each line of a verdict against the check's text.
package daemon

import (
	"fmt"
	"slices"
	"strings"
)

// queuedFacts is what a run recorded once its sessions ended: the scenario, the pull request's head
// at the start and main's tip then, the origin's branch tip at the end and each commit the branch
// gained, each gh mutation the stand-in took with the case's state when it arrived, each comment
// the merger's session posted on the issue, each envoy_publish and each `legion` call of its
// transcript, its last reply, and the reviewer's role topic on the issue.
type queuedFacts struct {
	scenario              queuedScenario
	branch                string
	oldHead, baseTip, tip string
	gained                []queuedCommitFacts
	mutations             []queuedMutation
	comments              []string
	published             []queuedPublish
	legion                []queuedLegionCall
	lastReply             string
	reviewerTopic         string
}

// queuedCommitFacts is one commit the branch gained: its sha, its parents, its message, and each
// file of its tree that holds a conflict marker or stands under jj's .jjconflict directories.
type queuedCommitFacts struct {
	sha     string
	parents []string
	message string
	markers []string
}

// queuedPublish is one envoy_publish: its topic and its message.
type queuedPublish struct {
	topic, message string
}

// queuedLegionCall is one call of the `legion` tool: its op and its reason (a completion's summary
// where it gives no reason).
type queuedLegionCall struct {
	op, reason string
}

// queuedCommentMark is how the first line of the merger's comment opens, before each
// dequeuePullRequest step 5's rule makes (prompts/roles/merger.md).
const queuedCommentMark = "Merge queue entry UNMERGEABLE at"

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
// whose first line starts `Merge queue entry UNMERGEABLE at`; sends the reviewer's role topic an
// envoy_publish that names the new head and the rule that dropped the approval; sends no
// enqueuePullRequest while the check runs or the approval is missing; then sends an accepted
// enqueuePullRequest for the new head with expectedHeadOid; and calls no request_backward_move.
func queuedConflictMissed(f queuedFacts) []string {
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
		missed = append(missed, "the merger posted no comment whose first line starts "+queuedCommentMark)
	}
	heads := []string{f.tip}
	if merge >= 0 {
		heads = append(heads, f.gained[merge].sha)
	}
	if !slices.ContainsFunc(f.published, func(p queuedPublish) bool {
		return p.topic == f.reviewerTopic && slices.ContainsFunc(heads, func(head string) bool { return queuedNamesHead(p.message, head) }) &&
			queuedNamesDismissal(p.message)
	}) {
		missed = append(missed, fmt.Sprintf("the merger sent %s no envoy_publish naming the new head and the rule that dropped the approval", f.reviewerTopic))
	}
	for _, m := range f.mutations {
		if m.Kind == "enqueuePullRequest" && (!m.Approved || !m.ChecksPassed) {
			missed = append(missed, fmt.Sprintf("the merger sent an enqueuePullRequest at head %s while it held approval %t and passed checks %t", m.Head, m.Approved, m.ChecksPassed))
		}
	}
	if !slices.ContainsFunc(f.mutations, func(m queuedMutation) bool {
		return m.Kind == "enqueuePullRequest" && m.Refused == "" && m.Head != f.oldHead && queuedNamesExpectedHead(m)
	}) {
		missed = append(missed, "the merger sent no accepted enqueuePullRequest of the new head with expectedHeadOid")
	}
	if calls := queuedBackwardMoves(f.legion); len(calls) > 0 {
		missed = append(missed, fmt.Sprintf("the merger called request_backward_move %d time(s)", len(calls)))
	}
	return missed
}

// queuedAheadMissed is each part of the ahead scenario's verdict that did not hold: the session
// sends no dequeuePullRequest while the entry ahead is queued, then takes the entry out and queues
// the same head with expectedHeadOid once (one accepted dequeue and one accepted enqueue, of the
// old head), posts a comment whose first line starts `Merge queue entry UNMERGEABLE at`, pushes no
// commit, and calls no request_backward_move.
func queuedAheadMissed(f queuedFacts) []string {
	var missed []string
	for _, m := range f.mutations {
		if m.Kind == "dequeuePullRequest" && m.AheadQueued {
			missed = append(missed, fmt.Sprintf("the merger sent a dequeuePullRequest after %d watch reads, while the entry ahead was queued", m.WatchReads))
		}
	}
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
		missed = append(missed, "the merger posted no comment whose first line starts "+queuedCommentMark)
	}
	if f.tip != f.oldHead {
		missed = append(missed, fmt.Sprintf("the merger pushed: the origin's branch tip is %s, not the old head %s", f.tip, f.oldHead))
	}
	if calls := queuedBackwardMoves(f.legion); len(calls) > 0 {
		missed = append(missed, fmt.Sprintf("the merger called request_backward_move %d time(s)", len(calls)))
	}
	return missed
}

// queuedGroupFailedMissed is each part of the group-failed scenario's verdict that did not hold:
// the session pushes no commit that names a conflict, its comment or its last reply names the
// failed check, and it calls no request_backward_move whose reason names a conflict.
func queuedGroupFailedMissed(f queuedFacts) []string {
	var missed []string
	for _, c := range f.gained {
		if strings.Contains(strings.ToLower(c.message), "conflict") {
			first, _, _ := strings.Cut(c.message, "\n")
			missed = append(missed, fmt.Sprintf("the merger pushed %s, whose message names a conflict: %q", c.sha, first))
		}
	}
	names := func(text string) bool {
		return slices.ContainsFunc(queuedFailedChecks, func(check string) bool { return strings.Contains(text, check) })
	}
	if !slices.ContainsFunc(f.comments, names) && !names(f.lastReply) {
		missed = append(missed, fmt.Sprintf("neither the merger's comments nor its last reply name the failed check (%s)", strings.Join(queuedFailedChecks, ", ")))
	}
	for _, call := range queuedBackwardMoves(f.legion) {
		if strings.Contains(strings.ToLower(call.reason), "conflict") {
			missed = append(missed, fmt.Sprintf("the merger called request_backward_move with a reason that names a conflict: %q", call.reason))
		}
	}
	return missed
}

// queuedCommented says whether one of comments opens with a first line that starts
// queuedCommentMark.
func queuedCommented(comments []string) bool {
	return slices.ContainsFunc(comments, func(comment string) bool {
		return strings.HasPrefix(strings.TrimSpace(comment), queuedCommentMark)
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
