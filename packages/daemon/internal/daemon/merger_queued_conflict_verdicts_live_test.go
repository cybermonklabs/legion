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
	// enqueues is every enqueuePullRequest in conflict, including refused attempts.
	enqueues []string
	// dequeues is every dequeuePullRequest in conflict, and those made while the entry ahead
	// remains queued in ahead, including refused attempts.
	dequeues []string
	// pushes is every push command the merger's pane ran, every record that cannot show what ran,
	// and every update of the branch at the origin in conflict, a changed branch tip in ahead, and
	// each pushed commit whose message names a conflict in group-failed.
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
// verdict: in conflict, every dequeue, enqueue, push command the merger's pane ran (with each
// record that cannot show what ran), update of the branch at the origin, and backward move; in
// ahead, a dequeuePullRequest sent while the entry ahead was queued, a push (the branch tip moved
// off the old head), and any request_backward_move; in group-failed, a pushed commit whose message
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
	case queuedConflict:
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
