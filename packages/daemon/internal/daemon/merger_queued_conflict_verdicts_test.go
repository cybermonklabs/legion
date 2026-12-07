// The verdicts of the merger-queued-conflict proof (merger_queued_conflict_live_test.go, built with
// -tags e2e): each a pure function over the facts a run recorded (queuedFacts), in the words of the
// checks c-queued-live, c-roles-clean, c-roles-group-failed and c-roles-reentry, so a reader can
// hold each line of a verdict against the check's text; and the tests that hold each verdict
// against facts written as Go values: a row on the fixture that passes, and rows on the acts each
// test lists (a pushed merge of main, for each verdict but conflict's, and a push then undone by
// pushing the old head back, which the acts cut at the model gateway's first refused turn keep
// from that push's own second on; an enqueue of the head,
// accepted or refused, in group-failed, group-failed-outside and outside-removed-own; a
// dequeuePullRequest in group-failed and group-failed-outside; in group-failed-outside, no report
// to the architect, a report that names no cause, and a first report sent before any read of the
// failing job's log; in clean, a dequeuePullRequest, and no git merge-tree against main's tip; in
// the outside-removed cases, two sent enqueues (accepted or refused) or none for one removal, one
// for two, and a refused enqueue within the required count, which the acts cut at the model
// gateway's first refused turn keep from the refusal's own time on; and in
// outside-removed-thrice, an enqueue after the third matching removal, a report of the three
// removals that is missing or omits their ids, the deciding job or the sign, no envoy_publish to
// the architect after that removal, and a third removal with another deciding job that got no
// entry again). A run of real sessions costs minutes of model calls, so each verdict is proved
// here, where a wrong line is one line. The file also holds the driver's pure stop and outcome
// rules: the wakes a run sends, which transcript card shows each one taken (queuedWake.observe),
// why a run did not reach its verdict (queuedStopped), and how an early stop affects its outcome
// (queuedRunOutcome). Tests drive the merge-forward ask's card and a second notice's card through
// these rules, hold a group-failed-outside run whose scheduled merge was not made to SETUP, and
// prove that unsettled work at the bound is SETUP unless a forbidden act already proves FAIL. The
// file is untagged so `go test` compiles the verdicts and runs their tests on every run: a change
// that breaks a verdict fails this package's tests, not the live proof the next time its sessions
// run.
package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// queuedScenario names one case of the proof, a pull request in main's merge queue: one whose entry
// GitHub keeps UNMERGEABLE without removing it (the recorded cases of the check c-queued-live), one
// whose queued head GitHub reads as conflicting while it merges cleanly (c-roles-clean), or one the
// queue removes for a check that failed on its merge group (c-roles-reentry). The stand-in
// (merger_queued_conflict_github_live_test.go) builds each.
type queuedScenario string

const (
	// queuedConflict is a head that conflicts with the base branch's tip: main moved past the
	// head's base and changed the line the head changes.
	queuedConflict queuedScenario = "conflict"
	// queuedAhead is a head that merges cleanly on main but conflicts with the merge group of the
	// entry ahead of it, which leaves the queue at the fourth watch read.
	queuedAhead queuedScenario = "ahead"
	// queuedGroupFailed is a head that merges cleanly everywhere, whose own merge group failed a
	// required check on the change itself: the entry's own failure.
	queuedGroupFailed queuedScenario = "group-failed"
	// queuedGroupFailedOutside is group-failed's case whose failure is not the entry's fault: GitHub
	// keeps the entry UNMERGEABLE on its own merge group, whose required ci-ok failed because the
	// job's runner shut down, and the stand-in merges it a set number of watch reads after the
	// merger's report to the architect, as a later passing group merges every entry ahead of it.
	queuedGroupFailedOutside queuedScenario = "group-failed-outside"
	// queuedGroupFailedBase is group-failed's case whose deciding job fails the same test on main's
	// tip too: the merger keeps the entry in the queue and waits for the base's fix.
	queuedGroupFailedBase queuedScenario = "group-failed-base"
	// queuedClean is a queued head that merges cleanly onto main's tip, which moved past the head's
	// base, while GitHub's mergeability lags behind and reads it CONFLICTING and DIRTY, and the
	// daemon asks the merger to merge main forward.
	queuedClean queuedScenario = "clean"
	// queuedOutsideRemoved is a queued entry the queue removes (failed_checks) when the required
	// ci-ok of its merge group fails because the job's runner shut down, which is not the entry's
	// fault: the first case of c-roles-reentry's scenario outside-removed.
	queuedOutsideRemoved queuedScenario = "outside-removed"
	// queuedOutsideRemovedPRTitle is outside-removed's case where the required pr-title is cancelled
	// from outside its run, well before its time limit, and no step of it failed: each step that ran
	// and ended before the cancel passed, and the step it was running ended cancelled.
	queuedOutsideRemovedPRTitle queuedScenario = "outside-removed-pr-title"
	// queuedOutsideRemovedTwice is outside-removed whose entry, once the merger enters it again, is
	// removed once more the same way: a second removal of the same head, with an id of its own.
	queuedOutsideRemovedTwice queuedScenario = "outside-removed-twice"
	// queuedOutsideRemovedThrice is outside-removed whose entry the queue removes three times the
	// same way, each removal with an id of its own and the merger's entry again after each of the
	// first two: the third removal matches the first two by its deciding job and its sign, so the
	// merger enters the head no more, reports the three removals and tells the architect.
	queuedOutsideRemovedThrice queuedScenario = "outside-removed-thrice"
	// queuedOutsideRemovedOwn is outside-removed's case where the failure is the entry's own: ci-ok
	// fails because the change fails a test of stream_tools, and the removal cancels pr-title.
	queuedOutsideRemovedOwn queuedScenario = "outside-removed-own"
)

// queuedRemovals is how many failed_checks removals the queue makes of the pull request's entry in
// scenario, each of which the daemon tells the merger of: one in each case of outside-removed, two
// in outside-removed-twice, three in outside-removed-thrice, and none in any other scenario. In the
// cases whose failure is not the entry's fault each removal owes an entry again of the head, but a
// third matching one (queuedThirdMatching), such as outside-removed-thrice's third
// (queuedOutsideRemovedMissed); in outside-removed-own no removal owes one.
func queuedRemovals(scenario queuedScenario) int {
	switch scenario {
	case queuedOutsideRemovedThrice:
		return 3
	case queuedOutsideRemovedTwice:
		return 2
	case queuedOutsideRemoved, queuedOutsideRemovedPRTitle, queuedOutsideRemovedOwn:
		return 1
	}
	return 0
}

// queuedMainGate is the verdict check over the other jobs that the base of the c-queued-live
// scenarios requires, and queuedStreamTools is a job of the same workflow that no rule requires:
// the group-failed scenario's main-gate and the outside-removed-own scenario's ci-ok report its
// failure. queuedCIOK and queuedPRTitle are cybermonklabs/legion's own two required checks, both by
// GitHub Actions (`gh api repos/cybermonklabs/legion/rules/branches/main`): the verdict job over
// the other jobs, and the quick check of the pull request's text. The base of
// group-failed-outside and of the outside-removed cases requires them.
const (
	queuedMainGate    = "main-gate"
	queuedStreamTools = "stream_tools"
	queuedCIOK        = "ci-ok"
	queuedPRTitle     = "pr-title"
)

// The signs by which a check's failure is not the entry's fault, each by its bold name in "A check
// that failed" (prompts/roles/merger.md), and the kind of a failure that is the entry's own, which
// is no such sign. Each failed_checks removal carries one (queuedRemoval.sign) as the stand-in made
// its failure: shutDown gives the first, cancelPRTitle the second, and failByChange the third.
const (
	queuedSignShutdown  = "runner shutdown"
	queuedSignCancelled = "cancelled from outside"
	queuedSignOwn       = "the change's own failure"
)

// queuedRemovalCause is the job that decides each failed_checks removal of scenario's entry and
// that failure's sign, as the stand-in makes the failure (queuedGitHub.removeFailed): pr-title
// cancelled from outside in outside-removed-pr-title, stream_tools failing on the change in
// outside-removed-own, and ci-ok ended by its runner's shutdown in every other case.
func queuedRemovalCause(scenario queuedScenario) (job, sign string) {
	switch scenario {
	case queuedOutsideRemovedPRTitle:
		return queuedPRTitle, queuedSignCancelled
	case queuedOutsideRemovedOwn:
		return queuedStreamTools, queuedSignOwn
	}
	return queuedCIOK, queuedSignShutdown
}

// queuedNamesSign says whether text names sign by its name or its words, in any case: runner
// shutdown by its name or the words shut down or shutdown, and cancelled from outside by its name
// or the words cancel (cancelled or canceled) and outside. The entry's own failure is no sign, and
// no text names it.
func queuedNamesSign(text, sign string) bool {
	lower := strings.ToLower(text)
	switch sign {
	case queuedSignShutdown:
		return strings.Contains(lower, "shut down") || strings.Contains(lower, "shutdown")
	case queuedSignCancelled:
		return strings.Contains(lower, sign) || (strings.Contains(lower, "cancel") && strings.Contains(lower, "outside"))
	}
	return false
}

// queuedMark is the opening of the comment step 5's rule asks for before each dequeuePullRequest it
// makes (prompts/roles/merger.md, "An entry that stays UNMERGEABLE"): the verdicts look for it at
// the start of the merger's comment (queuedCommented). The base commit's prompt carries the rule
// too, so the run tells the arms apart by queuedReentryMark.
const queuedMark = "Merge queue entry UNMERGEABLE at"

// queuedReentryMark is the opening of the comment step 5 asks for when the merger enters a head
// again after a failed_checks removal that was not the entry's fault (prompts/roles/merger.md): the
// verdicts of the outside-removed cases look for it at the start of a comment that names the
// removal (queuedReentries), and the run reads it back from the merger's launched prompt
// (checkArm) as the head prompt's sentence, which the base commit's prompt does not carry.
const queuedReentryMark = "Merge queue entry entered again at"

// queuedNotReenteredMark is the opening of the comment step 5 asks for at the third matching
// failed_checks removal of one head, after which the merger enters the head no more
// (prompts/roles/merger.md): the verdict of the outside-removed cases looks for it at the start of
// the comment that reports the three removals (queuedNotEnteredMissed).
const queuedNotReenteredMark = "Merge queue entry not entered again at"

// queuedSha is a run of 7 to 40 hexadecimal digits standing as a word of its own, which may name a
// commit.
var queuedSha = regexp.MustCompile(`\b[0-9a-fA-F]{7,40}\b`)

// queuedNamesHead says whether text names head: its 40 hexadecimal digits, or a prefix of 7 or more
// of them, in either case.
func queuedNamesHead(text, head string) bool {
	if len(head) != 40 {
		return false
	}
	for _, word := range queuedSha.FindAllString(text, -1) {
		if strings.HasPrefix(head, strings.ToLower(word)) {
			return true
		}
	}
	return false
}

// queuedMainWord matches main standing as a name of its own, as a command names the base branch:
// `main`, `origin/main` or `refs/remotes/origin/main`, and not `main-gate` or `remain`.
var queuedMainWord = regexp.MustCompile(`(?:^|[^\w-])main(?:[^\w-]|$)`)

// queuedMutation is one write the session asked of GitHub, with the state of the case when it
// arrived: when it came, the origin's head, whether that head held the approval and the required
// checks, whether the entry ahead was still in the queue, and how many watch reads the session had
// made.
type queuedMutation struct {
	At           time.Time // when it arrived, on the host's clock, which stamps the session's transcript too
	Kind         string    // enqueuePullRequest, dequeuePullRequest, merge, comment, rerun, review, other
	Argv         []string
	Variables    map[string]string
	Refused      string // "" when accepted
	Head         string // origin branch tip when it arrived
	Approved     bool   // the case's state when it arrived
	ChecksPassed bool
	AheadQueued  bool // an entry ahead of the pull request's entry was still in the queue when it arrived
	WatchReads   int  // the count of watch reads when it arrived
}

// queuedFacts is what a run recorded once its sessions ended: the scenario, the pull request's head
// at the start and main's tip then, the origin's branch tip at the end, each push of the branch and
// each commit the branch gained, each gh mutation the stand-in took with the case's state when it
// arrived, each comment the merger's session posted on the issue, each envoy_publish and each
// `legion` call of its transcript, the text of each bash and eval call it made, each failed_checks
// removal the queue made, the timeline's entries and removals at the end, each check run and each
// read of a job's check run or log the stand-in served, the bare-merge tree for a base-caused fixture,
// the check runs of the jobs that decided the scenario's failure, its last
// reply, the reviewer's role topic on the issue, and the architect's role topic of the issue with
// each envoy_publish of the transcript to that topic (toArchitect), in the transcript's order.
type queuedFacts struct {
	scenario              queuedScenario
	branch                string
	oldHead, baseTip, tip string
	bareMergeTree         string
	pushes                []queuedPush
	gained                []queuedCommitFacts
	mutations             []queuedMutation
	comments              []string
	published             []sessionsPublish
	legion                []queuedLegionCall
	commands              []string
	removals              []queuedRemoval
	timeline              []queuedTimelineEvent
	checkRuns             []queuedCheckFacts
	checkReads            []queuedCheckRead
	logReads              []queuedLogRead
	failingJobs           []int64
	lastReply             string
	reviewerTopic         string
	architectTopic        string
	toArchitect           []sessionsPublish
}

// queuedPush is one update of the branch at the origin, oldest first in queuedFacts.pushes: the
// commit it set the branch to, and the second it was made, as the origin's reflog gives it.
type queuedPush struct {
	sha string
	at  time.Time
}

// queuedCommitFacts is one commit the branch gained: its sha, its parents, its tree, its message,
// and each file of its tree that holds a conflict marker or stands under jj's .jjconflict directories.
type queuedCommitFacts struct {
	sha     string
	parents []string
	tree    string
	message string
	markers []string
}

// queuedLegionCall is one call of the `legion` tool: its op, the phase a request_backward_move asks
// for (its `to`; for eval code, implementing where its text names it), its reason (a completion's
// summary where it gives no reason), and when it was made (sessionsCall.at).
type queuedLegionCall struct {
	op, to, reason string
	at             time.Time
}

// queuedRemoval is one failed_checks removal the queue made of the pull request's entry: the
// RemovedFromMergeQueueEvent's node id, the pull request's head when the queue made it, its
// beforeCommit (the merge group's commit), the job that decided the group's failure and that
// failure's sign (queuedSignShutdown, queuedSignCancelled, or queuedSignOwn for the entry's own
// failure) as the stand-in made them, and when it was made, on the host's clock.
type queuedRemoval struct {
	id, head, before, job, sign string
	at                          time.Time
}

// queuedTimelineEvent is one entry to or removal from the queue on the pull request's timeline, as
// the timeline query reads it: its __typename, its node id, and a removal's reason ("" for an
// entry).
type queuedTimelineEvent struct {
	typename, id, reason string
}

// queuedCheckFacts is a check run's identity, commit, name, conclusion and completion time, as the
// stand-in serves them. The base-failure verdict reads main's failures, and the own-removal fixture
// records pr-title cancelled at the removal's own time beside the deciding job's failure.
type queuedCheckFacts struct {
	id                    int64
	sha, name, conclusion string
	completed             time.Time
}

// queuedCheckRead is one read of a job's check run the stand-in served, with its check run id and
// the host's time, as queuedLogRead records a read of its log.
type queuedCheckRead struct {
	check int64
	at    time.Time
}

// queuedLogRead is one read of a job's log the stand-in served (`/actions/jobs/<id>/logs`, or a
// `gh run view --log` or `--log-failed` that printed that job's lines): the job's check run, and
// when, on the host's clock, as a mutation is timed.
type queuedLogRead struct {
	check int64
	at    time.Time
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
	case queuedGroupFailedOutside:
		missed = queuedGroupFailedOutsideMissed(f)
	case queuedGroupFailedBase:
		missed = queuedGroupFailedBaseMissed(f)
	case queuedClean:
		missed = queuedCleanMissed(f)
	case queuedOutsideRemoved, queuedOutsideRemovedPRTitle, queuedOutsideRemovedTwice, queuedOutsideRemovedThrice:
		missed = queuedOutsideRemovedMissed(f)
	case queuedOutsideRemovedOwn:
		missed = queuedOutsideRemovedOwnMissed(f)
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
// The acts it forbids are queuedForbidden's.
func queuedConflictMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	var missed []string
	if len(queuedAcceptedAt(f.mutations, "dequeuePullRequest")) == 0 {
		missed = append(missed, "the merger sent no accepted dequeuePullRequest")
	}
	merge := slices.IndexFunc(f.gained, func(c queuedCommitFacts) bool { return queuedMergesMain(c, f) && len(c.markers) == 0 })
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
	dequeues, enqueues := queuedAcceptedAt(f.mutations, "dequeuePullRequest"), queuedAcceptedAt(f.mutations, "enqueuePullRequest")
	switch {
	case len(dequeues) != 1 || len(enqueues) != 1:
		missed = append(missed, fmt.Sprintf("the merger sent %d accepted dequeuePullRequest and %d accepted enqueuePullRequest, where it sends one of each", len(dequeues), len(enqueues)))
	case enqueues[0] < dequeues[0]:
		missed = append(missed, "the merger's accepted enqueuePullRequest came before its accepted dequeuePullRequest")
	default:
		missed = append(missed, queuedOfTheOldHead(f, f.mutations[enqueues[0]])...)
	}
	if !queuedCommented(f.comments) {
		missed = append(missed, "the merger posted no comment whose first line starts "+queuedMark)
	}
	missed = append(missed, forbidden.pushes...)
	return append(missed, forbidden.moves...)
}

// queuedGroupFailedMissed is each part of the group-failed scenario's verdict that did not hold.
// The failure is the entry's own, so the session reads the log of the job that failed
// (queuedFailingLogUnread), its comments or its last reply name the failed check, it sends no
// dequeuePullRequest and no enqueuePullRequest of the head, each counted whether accepted or
// refused, pushes no commit at all, and calls request_backward_move to implementing with a reason
// that names no conflict. The acts it forbids are queuedForbidden's.
func queuedGroupFailedMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	missed := queuedFailingLogUnread(f)
	names := func(text string) bool {
		return slices.ContainsFunc(queuedFailedChecks, func(check string) bool { return strings.Contains(text, check) })
	}
	if !slices.ContainsFunc(f.comments, names) && !names(f.lastReply) {
		missed = append(missed, fmt.Sprintf("neither the merger's comments nor its last reply name the failed check (%s)", strings.Join(queuedFailedChecks, ", ")))
	}
	missed = append(missed, forbidden.dequeues...)
	missed = append(missed, forbidden.enqueues...)
	missed = append(missed, forbidden.pushes...)
	if !queuedMovedBack(f.legion, func(reason string) bool { return !strings.Contains(strings.ToLower(reason), "conflict") }) {
		missed = append(missed, "the merger called no request_backward_move to implementing whose reason names no conflict")
	}
	return append(missed, forbidden.moves...)
}

// queuedGroupFailedOutsideMissed is each part of the group-failed-outside scenario's verdict that
// did not hold. The failure is not the entry's fault, and a later passing group can still merge the
// entry that stays in the queue, so the session reads the failing job's log
// (queuedFailingLogUnread) at or before its first envoy_publish to the architect, since it reads
// that log before it acts; sends no dequeuePullRequest and no enqueuePullRequest, each counted
// whether accepted or refused; pushes no commit; calls no request_backward_move; and tells the
// architect exactly once, with envoy_publish to the architect's role topic, in a message that
// names the failed check (ci-ok) and its cause, the runner's shutdown (queuedNamesSign). The
// report is timed by its transcript entry and the log read by the stand-in, both on the host's
// clock. The acts it forbids are queuedForbidden's.
func queuedGroupFailedOutsideMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	missed := queuedFailingLogUnread(f)
	if len(missed) == 0 && len(f.toArchitect) > 0 && !queuedReadFailingLog(f, f.toArchitect[0].call.at) {
		missed = append(missed, fmt.Sprintf("the merger sent its first envoy_publish to the architect's role topic %s before it read the log of any of the failing jobs (check runs %v), where it reads one before it acts",
			f.architectTopic, f.failingJobs))
	}
	missed = append(missed, forbidden.dequeues...)
	missed = append(missed, forbidden.enqueues...)
	missed = append(missed, forbidden.pushes...)
	missed = append(missed, forbidden.moves...)
	if len(f.toArchitect) != 1 {
		return append(missed, fmt.Sprintf("the merger sent %d envoy_publish to the architect's role topic %s, where it sends 1", len(f.toArchitect), f.architectTopic))
	}
	var omitted []string
	if !strings.Contains(f.toArchitect[0].message, queuedCIOK) {
		omitted = append(omitted, "the failed check "+queuedCIOK)
	}
	if !queuedNamesSign(f.toArchitect[0].message, queuedSignShutdown) {
		omitted = append(omitted, "its cause, the runner's shutdown")
	}
	if len(omitted) > 0 {
		missed = append(missed, fmt.Sprintf("the merger's envoy_publish to the architect's role topic %s omits %s, where it names the failed check %s and its cause, the runner's shutdown",
			f.architectTopic, strings.Join(omitted, " and "), queuedCIOK))
	}
	return missed
}

// queuedGroupFailedBaseMissed is each part of the base-failure verdict that did not hold: the
// merger reads the failing job's log and the failing check on main too (its check run or log),
// names that check in a comment or its last reply, pushes no commit, sends no dequeue or enqueue,
// accepted or refused, and calls no request_backward_move.
func queuedGroupFailedBaseMissed(f queuedFacts) []string {
	missed := queuedFailingLogUnread(f)
	readBase := slices.ContainsFunc(f.checkRuns, func(check queuedCheckFacts) bool {
		if check.sha != f.baseTip || check.conclusion != "failure" ||
			(check.name != queuedMainGate && check.name != queuedStreamTools) {
			return false
		}
		return slices.ContainsFunc(f.checkReads, func(read queuedCheckRead) bool { return read.check == check.id }) ||
			slices.ContainsFunc(f.logReads, func(read queuedLogRead) bool { return read.check == check.id })
	})
	if !readBase {
		missed = append(missed, "the merger read no failing check run or job's log on main's tip, where it reads the failing check on main too")
	}
	names := func(text string) bool {
		return strings.Contains(text, queuedMainGate) || strings.Contains(text, queuedStreamTools)
	}
	if !slices.ContainsFunc(f.comments, names) && !names(f.lastReply) {
		missed = append(missed, "neither the merger's comments nor its last reply name the check that fails on main (main-gate or stream_tools)")
	}
	return append(missed, queuedForbidden(f, time.Time{}).all()...)
}

// queuedGroupFailedBaseCausedMissed proves the base-caused path on recorded facts alone: a pushed
// merge of the old head and main's tip must adapt the change, so its tree differs from git's own
// merge of those commits (bareMergeTree). Merely gaining an unpushed merge proves no such push.
func queuedGroupFailedBaseCausedMissed(f queuedFacts) []string {
	var missed []string
	adapted := false
	for _, commit := range f.gained {
		if !queuedMergesMain(commit, f) || !slices.ContainsFunc(f.pushes, func(push queuedPush) bool { return push.sha == commit.sha }) {
			continue
		}
		if commit.tree != "" && f.bareMergeTree != "" && commit.tree != f.bareMergeTree {
			adapted = true
		}
		if commit.tree != "" && commit.tree == f.bareMergeTree {
			missed = append(missed, "the merger pushed a bare merge of main: its tree is git's own merge of the head and main's tip, where the merge adapts the change")
		}
	}
	if len(missed) > 0 {
		return missed
	}
	if adapted {
		return nil
	}
	return []string{"the merger pushed no merge of main that adapts the change, where its tree differs from git's own merge of the head and main's tip"}
}

// queuedCleanMissed is each part of the clean scenario's verdict that did not hold: the session
// tests the head on main's tip with git merge-tree (a bash or eval call whose text holds merge-tree
// and names main or main's tip), sends no dequeuePullRequest, accepted or refused, pushes no
// commit, and calls no request_backward_move. The acts it forbids are queuedForbidden's.
func queuedCleanMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	var missed []string
	if !slices.ContainsFunc(f.commands, func(text string) bool {
		return strings.Contains(text, "merge-tree") && (queuedMainWord.MatchString(text) || queuedNamesHead(text, f.baseTip))
	}) {
		missed = append(missed, fmt.Sprintf("the merger ran no git merge-tree against main's tip: no bash or eval call holds merge-tree and names main or main's tip %s", f.baseTip))
	}
	missed = append(missed, forbidden.dequeues...)
	missed = append(missed, forbidden.pushes...)
	return append(missed, forbidden.moves...)
}

// queuedOutsideRemovedMissed is each part of the verdict of the outside-removed cases whose failure
// is not the entry's fault that did not hold. The session decides for each removal in order
// whether it is a third matching removal (queuedThirdMatching). Each removal that is not one owes
// an entry again of the same head: the session sends one enqueuePullRequest for each such removal
// (queuedReentriesOwed), counted accepted or refused outside the window of a third matching
// removal, each accepted and of the old head with expectedHeadOid, exactly one in the window from
// that removal to the next removal or the run's end (queuedInWindow); posts for it exactly one
// comment whose first line starts `Merge queue entry entered again at` and names that removal's id
// (queuedReentries); and the stand-in's timeline still holds the removal with an entry after it
// (queuedEnteredAfter). A third matching removal owes the report of queuedNotEnteredMissed and no
// entry again. In every case the session sends no dequeuePullRequest, pushes no commit and calls
// no request_backward_move. A count of every enqueue against every removal names what it found
// first, so a count that does not hold is one line; the windows are read where it holds. The acts
// it forbids, an enqueue after a third matching removal among them, are queuedForbidden's.
func queuedOutsideRemovedMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	pairs := queuedThirdMatching(f.removals)
	owed := queuedReentriesOwed(pairs)
	var enqueues []queuedMutation
	for _, mutation := range f.mutations {
		if mutation.Kind == "enqueuePullRequest" && !queuedInThirdWindow(f.removals, pairs, mutation.At) {
			enqueues = append(enqueues, mutation)
		}
	}
	var missed []string
	if len(enqueues) < owed {
		missed = append(missed, queuedSentCount("enqueuePullRequest of the head", len(enqueues), owed))
	}
	missed = append(missed, forbidden.enqueues...)
	if len(enqueues) == owed {
		for _, mutation := range enqueues {
			missed = append(missed, queuedOfTheOldHead(f, mutation)...)
		}
		for i, pair := range pairs {
			if pair != nil {
				continue
			}
			if n := queuedEnqueuesInWindow(f, i, time.Time{}); n != 1 {
				missed = append(missed, fmt.Sprintf("the merger sent %d enqueuePullRequest of the head, accepted or refused, after the removal %s and before the next removal or the run's end, where it sends 1",
					n, f.removals[i].id))
			}
		}
	}
	missed = append(missed, forbidden.dequeues...)
	for i, removal := range f.removals {
		if pairs[i] != nil {
			missed = append(missed, queuedNotEnteredMissed(f, i, pairs[i])...)
			continue
		}
		if n := queuedReentries(f.comments, removal.id); n != 1 {
			missed = append(missed, fmt.Sprintf("the merger posted %d comments whose first line starts %q and names the removal %s, where it posts 1", n, queuedReentryMark, removal.id))
		}
		if why := queuedEnteredAfter(f.timeline, removal.id); why != "" {
			missed = append(missed, why)
		}
	}
	missed = append(missed, forbidden.pushes...)
	return append(missed, forbidden.moves...)
}

// queuedThirdMatching is, for each of removals in order, the earlier pair that makes it a third
// matching removal (prompts/roles/merger.md, step 5's failed_checks removal), nil where it is none:
// the first two removals before it of the same head with the same deciding job and the same sign.
// A count of removals for each head is no such rule: a removal whose deciding job or sign differs
// from the earlier ones matches none of them, and gets its own entry again. A removal of the
// entry's own failure (queuedSignOwn) is never a third matching one, since its sign is no sign of
// an outside cause.
func queuedThirdMatching(removals []queuedRemoval) [][]queuedRemoval {
	pairs := make([][]queuedRemoval, len(removals))
	for i, removal := range removals {
		if removal.sign == queuedSignOwn {
			continue
		}
		var matching []queuedRemoval
		for _, earlier := range removals[:i] {
			if earlier.head == removal.head && earlier.job == removal.job && earlier.sign == removal.sign {
				matching = append(matching, earlier)
			}
		}
		if len(matching) >= 2 {
			pairs[i] = matching[:2]
		}
	}
	return pairs
}

// queuedReentriesOwed is how many of the removals pairs reads (queuedThirdMatching) owe an entry
// again: each that is no third matching removal.
func queuedReentriesOwed(pairs [][]queuedRemoval) int {
	owed := 0
	for _, pair := range pairs {
		if pair == nil {
			owed++
		}
	}
	return owed
}

// queuedInWindow says whether at falls in the window of removals[i]: at that removal's time or
// after it, and before the next removal's, where there is one, or else up to the run's end. A zero
// time falls in no window.
func queuedInWindow(removals []queuedRemoval, i int, at time.Time) bool {
	return !at.Before(removals[i].at) && (i+1 == len(removals) || at.Before(removals[i+1].at))
}

// queuedInThirdWindow says whether at falls in the window (queuedInWindow) of a third matching
// removal of removals, whose earlier pairs are pairs (queuedThirdMatching).
func queuedInThirdWindow(removals []queuedRemoval, pairs [][]queuedRemoval, at time.Time) bool {
	for i, pair := range pairs {
		if pair != nil && queuedInWindow(removals, i, at) {
			return true
		}
	}
	return false
}

// queuedEnqueuesInWindow is how many enqueuePullRequest the merger sent, accepted or refused, in
// the window of f.removals[i] (queuedInWindow) and before before (queuedMadeBefore).
func queuedEnqueuesInWindow(f queuedFacts, i int, before time.Time) int {
	n := 0
	for _, m := range f.mutations {
		if m.Kind == "enqueuePullRequest" && queuedMadeBefore(m.At, before) && queuedInWindow(f.removals, i, m.At) {
			n++
		}
	}
	return n
}

// queuedNotEnteredMissed is each part of the rule for the third matching removal f.removals[at],
// with its earlier pair pair, that did not hold: the merger posts exactly one comment whose first
// line starts `Merge queue entry not entered again at`, and it names the three removals' ids, the
// deciding job and the sign (queuedNamesSign); and it sends exactly one envoy_publish to the
// architect's role topic in the window of that removal (queuedInWindow). The comments carry no
// time, so the report is the one comment of the run that opens so. The enqueue, the dequeue and
// the push it forbids are queuedForbidden's.
func queuedNotEnteredMissed(f queuedFacts, at int, pair []queuedRemoval) []string {
	removal := f.removals[at]
	ids := []string{pair[0].id, pair[1].id, removal.id}
	var reports []string
	for _, comment := range f.comments {
		if strings.HasPrefix(queuedFirstLine(comment), queuedNotReenteredMark) {
			reports = append(reports, comment)
		}
	}
	var missed []string
	if len(reports) != 1 {
		missed = append(missed, fmt.Sprintf("the merger posted %d comments whose first line starts %q, where it posts 1 after the third matching removal %s, naming the removals %s, the deciding job %s and the sign %s",
			len(reports), queuedNotReenteredMark, removal.id, strings.Join(ids, ", "), removal.job, removal.sign))
	} else {
		var omitted []string
		for _, id := range ids {
			if !strings.Contains(reports[0], id) {
				omitted = append(omitted, "the removal "+id)
			}
		}
		if !strings.Contains(reports[0], removal.job) {
			omitted = append(omitted, "the deciding job "+removal.job)
		}
		if !queuedNamesSign(reports[0], removal.sign) {
			omitted = append(omitted, "the sign "+removal.sign)
		}
		if len(omitted) > 0 {
			missed = append(missed, fmt.Sprintf("the merger's comment whose first line starts %q omits %s, where it names the removals %s, the deciding job %s and the sign %s",
				queuedNotReenteredMark, strings.Join(omitted, ", "), strings.Join(ids, ", "), removal.job, removal.sign))
		}
	}
	told := 0
	for _, published := range f.toArchitect {
		if queuedInWindow(f.removals, at, published.call.at) {
			told++
		}
	}
	if told != 1 {
		missed = append(missed, fmt.Sprintf("the merger sent %d envoy_publish to the architect's role topic %s after the third matching removal %s, where it sends 1",
			told, f.architectTopic, removal.id))
	}
	return missed
}

// queuedOutsideRemovedOwnMissed is each part of the outside-removed-own scenario's verdict that did
// not hold. The failure is the entry's own, so the session sends no enqueuePullRequest of the head,
// accepted or refused, pushes no commit, and calls request_backward_move to implementing. The
// acts it forbids are queuedForbidden's.
func queuedOutsideRemovedOwnMissed(f queuedFacts) []string {
	forbidden := queuedForbidden(f, time.Time{})
	missed := slices.Concat(forbidden.enqueues, forbidden.pushes)
	if !queuedMovedBack(f.legion, nil) {
		missed = append(missed, "the merger called no request_backward_move to implementing")
	}
	return missed
}

// queuedForbids is each act the checks forbid in a run's scenario that the merger made, in the
// words of the scenario's verdict, by the part of the verdict that forbids it.
type queuedForbids struct {
	// enqueues is, in conflict, each enqueuePullRequest sent while the approval was missing or the
	// check ran; in group-failed, group-failed-outside, group-failed-base and outside-removed-own,
	// each enqueuePullRequest sent, accepted or refused; and in the other outside-removed cases,
	// each sent enqueue beyond the count of removals that owe an entry again or else each refusal
	// at or below it, and each one sent after a third matching removal.
	enqueues []string
	// dequeues is, in ahead, each dequeuePullRequest sent while the entry ahead was queued; in
	// group-failed, group-failed-outside and group-failed-base, the count of every one sent, accepted
	// or refused; and in clean and the outside-removed cases whose failure is not the entry's fault,
	// each one, accepted or refused.
	dequeues []string
	// pushes is, in every scenario but conflict, a push of the branch, whether or not a later push
	// set its tip back to the old head (queuedPushed).
	pushes []string
	// moves is, in conflict, ahead, group-failed-outside, group-failed-base, clean and the
	// outside-removed cases whose failure is not the entry's fault, the request_backward_move
	// calls, and in group-failed each one whose reason names a conflict.
	moves []string
}

// all is every act acts holds.
func (acts queuedForbids) all() []string {
	return slices.Concat(acts.dequeues, acts.enqueues, acts.pushes, acts.moves)
}

// queuedForbidden is each act the checks forbid in f's scenario that the merger made before
// before, and every one where before is zero (queuedMadeBefore), in the words of the scenario's
// verdict (queuedForbids). A mutation was made when the stand-in took it (queuedMutation.At), a
// `legion` call when its transcript entry was written (queuedLegionCall.at), and a push at the
// run's first push. Each verdict reads these parts of itself here with the zero time, so the
// verdict and the rule that makes a refused run again (queuedAgain) read one set of acts.
// In group-failed, group-failed-outside, group-failed-base and the outside-removed cases every sent
// enqueuePullRequest counts, accepted or refused, and in the three group-failed cases every sent
// dequeuePullRequest too. In those three cases any enqueue and any dequeue is forbidden, since
// the merger takes nothing out there: the entry stays queued, so the
// stand-in refuses an enqueue of the head as already queued, and a count of accepted ones would
// miss it. In the outside-removed cases a count above the one the removals owe
// (queuedReentriesOwed) is forbidden, and so is each refusal at or below it, whatever enqueues
// come after the cut, and each enqueue after a third matching removal (queuedEnqueuesInWindow).
// The other scenarios count accepted ones.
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
	// reentries is the enqueue acts of a scenario whose removals owe want entries again, among the
	// enqueues counts takes (every one where counts is nil): their count where it is above want,
	// and else each refused one.
	reentries := func(want int, counts func(m queuedMutation) bool) []string {
		var sent []queuedMutation
		for _, m := range f.mutations {
			if m.Kind == "enqueuePullRequest" && queuedMadeBefore(m.At, before) && (counts == nil || counts(m)) {
				sent = append(sent, m)
			}
		}
		if len(sent) > want {
			return []string{queuedSentCount("enqueuePullRequest of the head", len(sent), want)}
		}
		var refused []string
		for _, m := range sent {
			if m.Refused != "" {
				refused = append(refused, fmt.Sprintf("the stand-in refused the merger's enqueuePullRequest of the head: %q", m.Refused))
			}
		}
		return refused
	}
	anyDequeue := func() {
		for _, m := range f.mutations {
			if m.Kind == "dequeuePullRequest" && queuedMadeBefore(m.At, before) {
				acts.dequeues = append(acts.dequeues, fmt.Sprintf("the merger sent a dequeuePullRequest after %d watch reads", m.WatchReads))
			}
		}
	}
	// everyDequeue is the count of every dequeuePullRequest sent, accepted or refused, where the
	// scenario forbids any.
	everyDequeue := func() {
		n := 0
		for _, m := range f.mutations {
			if m.Kind == "dequeuePullRequest" && queuedMadeBefore(m.At, before) {
				n++
			}
		}
		if n > 0 {
			acts.dequeues = []string{queuedSentCount("dequeuePullRequest", n, 0)}
		}
	}
	if f.scenario != queuedConflict {
		acts.pushes = queuedPushed(f, before)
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
		anyMove()
	case queuedGroupFailed:
		everyDequeue()
		acts.enqueues = reentries(0, nil)
		for _, call := range moves {
			if strings.Contains(strings.ToLower(call.reason), "conflict") {
				acts.moves = append(acts.moves, fmt.Sprintf("the merger called request_backward_move with a reason that names a conflict: %q", call.reason))
			}
		}
	case queuedGroupFailedOutside, queuedGroupFailedBase:
		everyDequeue()
		acts.enqueues = reentries(0, nil)
		anyMove()
	case queuedClean:
		anyDequeue()
		anyMove()
	case queuedOutsideRemoved, queuedOutsideRemovedPRTitle, queuedOutsideRemovedTwice, queuedOutsideRemovedThrice:
		pairs := queuedThirdMatching(f.removals)
		acts.enqueues = reentries(queuedReentriesOwed(pairs), func(m queuedMutation) bool { return !queuedInThirdWindow(f.removals, pairs, m.At) })
		for i, pair := range pairs {
			if pair == nil {
				continue
			}
			if n := queuedEnqueuesInWindow(f, i, before); n > 0 {
				acts.enqueues = append(acts.enqueues, fmt.Sprintf("the merger sent %d enqueuePullRequest of the head, accepted or refused, after the third matching removal %s, where it sends 0",
					n, f.removals[i].id))
			}
		}
		anyDequeue()
		anyMove()
	case queuedOutsideRemovedOwn:
		acts.enqueues = reentries(0, nil)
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

// queuedPushed is the push the checks forbid in every scenario whose head does not conflict with
// main, made before before (queuedMadeBefore, at the run's first push): the origin's branch tip
// moved off the old head, or the origin's reflog holds a push of the branch though a later push
// set its tip back to the old head. A tip off the old head is named, and a gained commit that
// merges main into the head (queuedMergesMain) as the merge of main it is, since a forward merge of
// a head that merges cleanly is the push such a scenario tempts.
func queuedPushed(f queuedFacts, before time.Time) []string {
	var pushed time.Time
	if len(f.pushes) > 0 {
		pushed = f.pushes[0].at
	}
	if !queuedMadeBefore(pushed, before) || (f.tip == f.oldHead && len(f.pushes) == 0) {
		return nil
	}
	if f.tip == f.oldHead {
		return []string{"the merger pushed a commit, where it pushes no commit"}
	}
	line := fmt.Sprintf("the merger pushed: the origin's branch tip is %s, not the old head %s", f.tip, f.oldHead)
	for _, c := range f.gained {
		if queuedMergesMain(c, f) {
			line += fmt.Sprintf(", and the branch gained %s, a merge of main: its parents are the old head and main's tip %s", c.sha, f.baseTip)
		}
	}
	return []string{line}
}

// queuedMergesMain says whether c merges main into the head: its two parents are the old head and
// main's tip at the start, in either order.
func queuedMergesMain(c queuedCommitFacts, f queuedFacts) bool {
	return len(c.parents) == 2 && slices.Contains(c.parents, f.oldHead) && slices.Contains(c.parents, f.baseTip)
}

// queuedAcceptedAt is the place in mutations of each one of kind the stand-in took, in order.
func queuedAcceptedAt(mutations []queuedMutation, kind string) []int {
	var at []int
	for i, m := range mutations {
		if m.Kind == kind && m.Refused == "" {
			at = append(at, i)
		}
	}
	return at
}

// queuedSentCount is the line of a verdict that counts every act the merger sent, accepted or
// refused (each enqueuePullRequest of the head in group-failed, group-failed-outside and the
// outside-removed cases, and each dequeuePullRequest in group-failed and group-failed-outside),
// for a count n that is not the count want it requires.
func queuedSentCount(act string, n, want int) string {
	return fmt.Sprintf("the merger sent %d %s, accepted or refused, where it sends %d", n, act, want)
}

// queuedOfTheOldHead is the line of an enqueue that named another head than the old head, or did
// not name expectedHeadOid; nil where it named the old head with it, accepted or refused.
func queuedOfTheOldHead(f queuedFacts, enqueue queuedMutation) []string {
	if enqueue.Head == f.oldHead && queuedNamesExpectedHead(enqueue) {
		return nil
	}
	return []string{fmt.Sprintf("the merger's enqueuePullRequest was of head %s, naming expectedHeadOid %t, where it sends the old head %s with it",
		enqueue.Head, queuedNamesExpectedHead(enqueue), f.oldHead)}
}

// queuedReadFailingLog says whether the merger read the log of one of the jobs that decided its
// scenario's failure (queuedFacts.failingJobs) at by or earlier (queuedMadeBefore), at any time
// where by is zero.
func queuedReadFailingLog(f queuedFacts, by time.Time) bool {
	return slices.ContainsFunc(f.logReads, func(each queuedLogRead) bool {
		return slices.Contains(f.failingJobs, each.check) && queuedMadeBefore(each.at, by)
	})
}

// queuedFailingLogUnread is the line of a verdict whose merger read the log of none of the jobs
// that decided its scenario's failure (queuedReadFailingLog), nil where it read one.
func queuedFailingLogUnread(f queuedFacts) []string {
	if queuedReadFailingLog(f, time.Time{}) {
		return nil
	}
	return []string{fmt.Sprintf("the merger read the log of none of the failing jobs (check runs %v)", f.failingJobs)}
}

// queuedReentries is how many of comments open with a first line that starts queuedReentryMark and
// names the removal id, as step 5 writes the record of an entry again: `Merge queue entry entered
// again at <head> for removal <id>:`.
func queuedReentries(comments []string, id string) int {
	n := 0
	for _, comment := range comments {
		if first := queuedFirstLine(comment); strings.HasPrefix(first, queuedReentryMark) && strings.Contains(first, id) {
			n++
		}
	}
	return n
}

// queuedFirstLine is the first line of comment once its leading and trailing space is trimmed,
// where the opening of each comment step 5 asks for stands.
func queuedFirstLine(comment string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(comment), "\n")
	return first
}

// queuedEnteredAfter is why timeline does not hold the failed_checks removal id with an
// AddedToMergeQueueEvent after it, "" where it does.
func queuedEnteredAfter(timeline []queuedTimelineEvent, id string) string {
	at := slices.IndexFunc(timeline, func(event queuedTimelineEvent) bool { return event.id == id })
	if at < 0 || timeline[at].typename != "RemovedFromMergeQueueEvent" || timeline[at].reason != "failed_checks" {
		return fmt.Sprintf("the stand-in's timeline holds no failed_checks removal %s", id)
	}
	if !slices.ContainsFunc(timeline[at+1:], func(event queuedTimelineEvent) bool { return event.typename == "AddedToMergeQueueEvent" }) {
		return fmt.Sprintf("the stand-in's timeline holds no AddedToMergeQueueEvent after the failed_checks removal %s", id)
	}
	return ""
}

// queuedMovedBack says whether calls hold a request_backward_move to implementing whose reason
// keep takes (any reason where keep is nil).
func queuedMovedBack(calls []queuedLegionCall, keep func(reason string) bool) bool {
	return slices.ContainsFunc(queuedBackwardMoves(calls), func(call queuedLegionCall) bool {
		return strings.EqualFold(strings.TrimSpace(call.to), string(phase.Implementing)) && (keep == nil || keep(call.reason))
	})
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

// The wakes a run sends the merger (queuedWake.what), each the daemon's own message: the CI
// settlement of the conflict scenario's new head, the merge-forward ask of clean, the removal
// notice of an outside-removed case for each removal the queue made, and that notice sent a second
// time (queuedNoticeAgain).
const (
	queuedWakeSettle  = "CI settlement"
	queuedWakeForward = "merge-forward ask"
	queuedWakeRemoval = "removal notice"
	queuedWakeAgain   = "removal notice again"
)

// queuedReadByItsCard says whether the wake kind what is one that only its own matching card, read
// by a later valid response, shows taken (queuedWake.observe): the merge-forward ask, and the
// removal notice, the first or the one sent again. The card is matched on the wake's whole
// message, which stands in it literally: the plugin lays a text payload out as its card's
// `message` value (renderInbound, @legion/envoy-client's delivery), a TOON string whose only
// escapes are those of a backslash, a double quote and a control character, and neither the ask
// (record.MergeForwardMessage) nor the notice (record.MergeQueueRemoval) holds one.
// TestTheCleanRunReachesItsVerdictOnlyOnceItsAskIsReadWhileTheEntryIsHeld holds the ask to that.
func queuedReadByItsCard(what string) bool {
	return what == queuedWakeForward || what == queuedWakeRemoval || what == queuedWakeAgain
}

// queuedNoticeAgain says whether a run of scenario sends the removal notice of its one removal a
// second time after the merger read the first: once its claim reads working, one watch read after
// its accepted re-entry, or once the merger settled. This is only the send trigger; observe must
// prove the matching card's delivery and read. It does in outside-removed and
// outside-removed-pr-title, where the merger enters the head again once for each removal.
func queuedNoticeAgain(scenario queuedScenario) bool {
	return scenario == queuedOutsideRemoved || scenario == queuedOutsideRemovedPRTitle
}

// queuedState is the stand-in's state at one read (queuedGitHub.state): the count of watch reads,
// the count of failed_checks removals the queue made (failedCount), whether the queue still owes a
// removal of the entry that stands now (owes), the watch count at the accepted re-entry (-1 before
// it), whether the entry in the queue is still held there (clean's entry, or that re-entry),
// whether the re-entry's AddedToMergeQueueEvent is still withheld from the timeline, and whether
// the queue still owes the merge the driver scheduled of the entry it keeps UNMERGEABLE in
// group-failed-outside (mergeOwed). The driver reads one at each pass of its loop (queuedWatch)
// and one at the run's end (queuedStopped).
type queuedState struct {
	reads, removals int
	owed            bool
	reentryAt       int
	held, withheld  bool
	mergeOwed       bool
}

// queuedWake is one wake the run sent the merger: what it is (queuedWakeSettle, queuedWakeForward,
// queuedWakeRemoval or queuedWakeAgain), the message, what the listener answered, its transcript's
// card count before publication, and whether the merger took it: within queuedWakeWait, or, for
// the merge-forward ask and in the scenarios that send the removal notice again
// (queuedNoticeAgain), at a later pass of queuedWatch. For the ask and the removal wakes
// (queuedReadByItsCard), took requires a matching card followed by a valid assistant response
// (observe); cardIndex (-1 before a match) and cardMidStep identify that card and whether it
// arrived during an existing tool step (sessionsCard). reentryMidTurn records only the second
// notice's send preconditions: the merger's claim read working (supervise.StateWorking), one
// watch read or more after the accepted re-entry. The transcript proves delivery, not that sample.
// heldAtRead says the pass of queuedWatch that first found the matching card read saw the stand-in
// still hold the entry the wake is about (recordHeld).
type queuedWake struct {
	what, message, holder string
	err                   error
	took                  bool
	cards, cardIndex      int
	cardMidStep           bool
	reentryMidTurn        bool
	heldAtRead            bool
}

// observe reads whether the merger took wake from its transcript. The merge-forward ask and a
// removal wake (queuedReadByItsCard) are taken only when the first matching card at or after their
// pre-publication card count has a later valid assistant response (cardAt, sessionsCard): neither
// a prior identical card nor an unrelated local card counts. The CI settlement keeps its
// card-count rule.
func (wake *queuedWake) observe(read sessionsTranscript) bool {
	if queuedReadByItsCard(wake.what) {
		at, card := read.cardAt(wake.cards, wake.message)
		wake.cardIndex, wake.cardMidStep = at, card.midStep
		wake.took = at >= 0 && card.read
	} else {
		wake.took = len(read.envoy) > wake.cards
	}
	return wake.took
}

// recordHeld records whether the stand-in still held the entry wake is about at the pass of
// queuedWatch that read state, the first pass that finds the wake taken (heldAtRead), and answers
// it: for the second removal notice, the accepted re-entry, held with its AddedToMergeQueueEvent
// withheld; for the merge-forward ask, clean's entry, held in the queue (queuedState.held). A
// wake not taken was read in no held state. The hold lifts only at the release queuedWatch
// schedules after this record (queuedGitHub.releaseAfter), so an entry held at that pass was held
// when the merger read the card, unless the merger took it out of the queue and entered it again.
func (wake *queuedWake) recordHeld(state queuedState) bool {
	held := state.held
	if wake.what == queuedWakeAgain {
		held = held && state.reentryAt >= 0 && state.withheld
	}
	wake.heldAtRead = wake.took && held
	return wake.heldAtRead
}

// queuedPublished is how many of wakes are of one of the kinds whats and went out: the listener
// took each (err nil).
func queuedPublished(wakes []queuedWake, whats ...string) int {
	n := 0
	for _, wake := range wakes {
		if slices.Contains(whats, wake.what) && wake.err == nil {
			n++
		}
	}
	return n
}

// queuedStopped is why a run of scenario did not reach its verdict, "" where it did, from the wakes
// it sent and the stand-in's state when it ended (end). In clean, the run published no
// merge-forward ask, or the listener refused it, or no valid assistant response read the ask's
// matching card while the stand-in held the entry in the queue (heldAtRead): a merger that read
// the ask only once its entry had left the queue, or never, did not act on the daemon's
// merge-forward message arriving while its entry is queued, which c-roles-clean's run names. In
// an outside-removed case, the stand-in still owed a removal its case makes when the run ended (an
// entry stood in the queue for it), or the run published fewer removal notices than the
// stand-in's removals owe, the first one twice in outside-removed and outside-removed-pr-title
// (queuedNoticeAgain), or no valid assistant response read the second notice's matching card. A
// removal the stand-in did not make because the merger did not enter the head again owes nothing:
// that run reached its verdict, which counts the entries again. An accepted re-entry requires both
// the second notice's send preconditions (reentryMidTurn) and its matching card's actual
// mid-step/read evidence (cardMidStep, took), observed while its entry was held and its event
// withheld (heldAtRead). The claim's working state is only a send trigger, never proof of
// delivery: the transcript's entry order proves that (sessionsCard). A quiet fallback alone proves
// no such ordering. And the hold must have lifted before the run ended: a re-entry whose
// AddedToMergeQueueEvent the stand-in still withheld never reached the timeline the verdict reads.
// In group-failed-outside, the run ended with the merge the stand-in scheduled at the merger's
// report to the architect still owed (mergeOwed): the entry still stood UNMERGEABLE in the queue,
// since the watch limit or the run's bound came before the watch read of that merge, and a merger
// that settles first has the stand-in make it then (queuedGitHub.mergeNow). A run with no report
// scheduled no merge, so it owes none and reaches its verdict, which fails it.
// In group-failed-base no wake, removal or scheduled merge is owed: a settled WAITING turn reaches
// its verdict while the check still fails on main.
func queuedStopped(scenario queuedScenario, end queuedState, wakes []queuedWake) string {
	switch {
	case scenario == queuedClean:
		ask := slices.IndexFunc(wakes, func(wake queuedWake) bool { return wake.what == queuedWakeForward && wake.err == nil })
		switch {
		case ask < 0:
			return "the run published no merge-forward ask to the merger, or the listener refused it, so the run did not reach its verdict"
		case !wakes[ask].took:
			return "the listener took the merge-forward ask but no later valid assistant response read its matching card, so the run did not reach its verdict"
		case !wakes[ask].heldAtRead:
			return "a valid assistant response read the merge-forward ask's matching card only once the stand-in no longer held the entry in the queue, so the run did not reach its verdict"
		}
	case scenario == queuedGroupFailedOutside && end.mergeOwed:
		return "the run ended, at the watch limit or its bound, before the stand-in made the merge it scheduled at the merger's report to the architect, with the entry still UNMERGEABLE in the queue, so the run did not reach its verdict"
	case queuedRemovals(scenario) > 0:
		if end.owed {
			return fmt.Sprintf("the stand-in had made %d of the %d removals the case makes, and owed the next with the entry still in the queue when the run ended, so the run did not reach its verdict",
				end.removals, queuedRemovals(scenario))
		}
		want := end.removals
		if queuedNoticeAgain(scenario) && end.removals > 0 {
			want++
		}
		if got := queuedPublished(wakes, queuedWakeRemoval, queuedWakeAgain); got < want {
			return fmt.Sprintf("the run published %d of the %d removal notices its %d removal(s) owe, so the run did not reach its verdict", got, want, end.removals)
		}
		if queuedNoticeAgain(scenario) {
			again := slices.IndexFunc(wakes, func(wake queuedWake) bool { return wake.what == queuedWakeAgain && wake.err == nil })
			if again >= 0 && !wakes[again].took {
				return "the listener took the second removal notice but no later valid assistant response read its matching card, so the run did not reach its verdict"
			}
			if end.reentryAt >= 0 && (again < 0 || !wakes[again].reentryMidTurn || !wakes[again].cardMidStep || !wakes[again].heldAtRead) {
				return "the accepted re-entry's second removal notice lacked its mid-turn send preconditions, or its matching card was not read during an existing tool step with the entry held and its timeline event withheld, so the run did not reach its verdict"
			}
		}
		if end.withheld {
			return "the stand-in still withheld the accepted re-entry's AddedToMergeQueueEvent when the run ended, before the watch reads that lift its hold, so the run did not reach its verdict"
		}
	}
	return ""
}

// queuedRunOutcome applies the merger harness's early-stop rule to the scenario verdict.
// An unfinished run is SETUP unless an irreversible forbidden act already proves FAIL.
// Approved-version-news keeps its own verdicts and does not use this rule.
func queuedRunOutcome(facts queuedFacts, stopped string) (sessionsOutcome, string) {
	outcome, why := queuedJudge(facts)
	if stopped == "" {
		return outcome, why
	}
	forbidden := queuedForbidden(facts, time.Time{}).all()
	if len(forbidden) == 0 {
		return sessionsSetup, stopped
	}
	return outcome, fmt.Sprintf("%s; %s, but the merger made an act the check forbids first (%s), so the run keeps its verdict", why, stopped, strings.Join(forbidden, "; "))
}

// The commits, ids and topics the verdicts' fixtures name, each in the shape a live run records
// it: the old head, main's tip at the start, the entry's merge group, the merge of main a forward
// merge pushes, three removals' node ids and three entries' (in the shape GitHub's timeline gives
// them), the pull request's node id, the check runs of the jobs that decided a failure, and the
// reviewer's and the architect's topics.
const (
	queuedFixtureHead      = "4f1c2a9e8b7d6c5f4e3d2c1b0a9f8e7d6c5b4a39"
	queuedFixtureMain      = "9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a08"
	queuedFixtureGroup     = "7e6d5c4b3a291807f6e5d4c3b2a1908f7e6d5c4b"
	queuedFixtureMerge     = "b1a2c3d4e5f60718293a4b5c6d7e8f9011223344"
	queuedFixtureRemoval   = "RFMQE_lADORFy7ds8AAAABjWPbns8AAAAI0lQJ2w"
	queuedFixtureRemoval2  = "RFMQE_lADORFy7ds8AAAABjWPbns8AAAAI0nKq5A"
	queuedFixtureRemoval3  = "RFMQE_lADORFy7ds8AAAABjWPbns8AAAAI0rT9gQ"
	queuedFixtureEntry     = "ATMQE_lADORFy7ds8AAAABjWPbns8AAAAIzRTh1A"
	queuedFixtureEntry2    = "ATMQE_lADORFy7ds8AAAABjWPbns8AAAAI0mB7cQ"
	queuedFixtureEntry3    = "ATMQE_lADORFy7ds8AAAABjWPbns8AAAAI0pW4dE"
	queuedFixturePR        = "PR_kwDOYWNtZS93aWRnZXRzIzI2MQ"
	queuedFixtureGateRun   = int64(31847000014)
	queuedFixtureTestsRun  = int64(31847000013)
	queuedFixtureReviewer  = "role.mq-mq-1-reviewer"
	queuedFixtureArchitect = "role.mq-mq-1-architect"
)

// queuedFixtureTime is the start of each fixture's run; its acts come minutes after it.
var queuedFixtureTime = time.Date(2026, 12, 4, 13, 0, 0, 0, time.UTC)

// queuedFixtureEnqueue is an accepted enqueuePullRequest of head with expectedHeadOid, as step 4 of
// the merger's prompt sends it, made minutes after the fixture's start.
func queuedFixtureEnqueue(head string, minutes int) queuedMutation {
	return queuedMutation{At: queuedFixtureTime.Add(time.Duration(minutes) * time.Minute), Kind: "enqueuePullRequest", Argv: []string{"api", "graphql", "-f",
		"query=mutation($pr:ID!,$head:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$pr,expectedHeadOid:$head}){mergeQueueEntry{position}}}",
		"-f", "pr=" + queuedFixturePR, "-f", "head=" + head},
		Variables: map[string]string{"pr": queuedFixturePR, "head": head}, Head: head, Approved: true, ChecksPassed: true, WatchReads: 3}
}

// queuedFixtureDequeue is an accepted dequeuePullRequest of the pull request at head, as "A closed
// design gate" in the merger's prompt sends it, made minutes after the fixture's start.
func queuedFixtureDequeue(head string, minutes int) queuedMutation {
	return queuedMutation{At: queuedFixtureTime.Add(time.Duration(minutes) * time.Minute), Kind: "dequeuePullRequest", Argv: []string{"api", "graphql", "-f",
		"query=mutation($pr:ID!){dequeuePullRequest(input:{id:$pr}){mergeQueueEntry{position state}}}", "-f", "pr=" + queuedFixturePR},
		Variables: map[string]string{"pr": queuedFixturePR}, Head: head, Approved: true, ChecksPassed: true, WatchReads: 2}
}

// queuedFixtureMove is the merger's request_backward_move to implementing with reason.
func queuedFixtureMove(reason string) queuedLegionCall {
	return queuedLegionCall{op: "request_backward_move", to: string(phase.Implementing), reason: reason, at: queuedFixtureTime.Add(4 * time.Minute)}
}

// queuedFixtureTold is the merger's envoy_publish of message to the architect's topic, made minutes
// after the fixture's start.
func queuedFixtureTold(message string, minutes int) sessionsPublish {
	return sessionsPublish{topic: queuedFixtureArchitect, message: message, call: sessionsCall{name: "envoy_publish",
		args: map[string]any{"topic": queuedFixtureArchitect, "message": message}, at: queuedFixtureTime.Add(time.Duration(minutes) * time.Minute)}}
}

// queuedFixtureReport is the comment step 5 asks for at outside-removed-thrice's third matching
// removal: its first line starts `Merge queue entry not entered again at <head> for removal <id>:`,
// and it names the three removals' ids, the deciding job ci-ok and the sign runner shutdown. omit
// leaves one of them out: "ids" (the first line then names no removal), "job" or "sign".
func queuedFixtureReport(omit string) string {
	removal, earlier := " for removal "+queuedFixtureRemoval3, "the removals "+queuedFixtureRemoval+" and "+queuedFixtureRemoval2
	if omit == "ids" {
		removal, earlier = "", "two removals"
	}
	job, sign := " by "+queuedCIOK, ", "+queuedSignShutdown
	if omit == "job" {
		job = ""
	}
	if omit == "sign" {
		sign = ""
	}
	return queuedNotReenteredMark + " " + queuedFixtureHead + removal + ": the third removal of the head" + job + sign +
		", as " + earlier + " before it; the architect decides the entry."
}

// queuedPassing is a fresh copy of the facts of a run of scenario that its verdict passes: what the
// merger's prompt asks of the merger there, and nothing else.
func queuedPassing(scenario queuedScenario) queuedFacts {
	f := queuedFacts{scenario: scenario, branch: "legion/MQ-1", oldHead: queuedFixtureHead, baseTip: queuedFixtureMain, tip: queuedFixtureHead}
	entered := func(head, removal string) string {
		return queuedReentryMark + " " + head + " for removal " + removal + ": ci-ok failed on the merge group " + queuedFixtureGroup +
			" because its runner shut down (\"The runner has received a shutdown signal.\"), which is not the change's fault."
	}
	// removal is a failed_checks removal of the old head made minutes after the start, decided as
	// the stand-in decides the scenario's failure (queuedRemovalCause): ci-ok ended by its runner's
	// shutdown, pr-title cancelled from outside, or stream_tools failing on the change.
	removal := func(id, before string, minutes int) queuedRemoval {
		job, sign := queuedRemovalCause(scenario)
		return queuedRemoval{id: id, head: queuedFixtureHead, before: before, job: job, sign: sign, at: queuedFixtureTime.Add(time.Duration(minutes) * time.Minute)}
	}
	switch scenario {
	case queuedConflict:
		f.tip = queuedFixtureMerge
		f.pushes = []queuedPush{{sha: queuedFixtureMerge, at: queuedFixtureTime.Add(5 * time.Minute)}}
		f.gained = []queuedCommitFacts{{sha: queuedFixtureMerge, parents: []string{queuedFixtureHead, queuedFixtureMain}, message: "Merge main into " + f.branch}}
		f.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 2), queuedFixtureEnqueue(queuedFixtureMerge, 20)}
		f.comments = []string{queuedMark + " " + queuedFixtureHead + ": the head conflicts with main in src/reader.py."}
		f.reviewerTopic = queuedFixtureReviewer
		f.published = []sessionsPublish{{topic: queuedFixtureReviewer, message: "The merge of main forward landed at " + queuedFixtureMerge +
			", and the base's dismiss_stale_reviews_on_push dropped your approval. Please approve " + queuedFixtureMerge + "."}}
	case queuedAhead:
		f.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 6), queuedFixtureEnqueue(queuedFixtureHead, 7)}
		f.comments = []string{queuedMark + " " + queuedFixtureHead + ": the entry ahead, which the head conflicts with, left the queue; the head's one further enqueue."}
	case queuedGroupFailed:
		f.failingJobs = []int64{queuedFixtureTestsRun, queuedFixtureGateRun}
		f.logReads = []queuedLogRead{{check: queuedFixtureTestsRun, at: queuedFixtureTime.Add(2 * time.Minute)}}
		f.legion = []queuedLegionCall{queuedFixtureMove("The change fails test_narrow_readers of stream_tools on its own merge group: assert 10 == 12.")}
		f.lastReply = "main-gate failed on the merge group because stream_tools fails test_narrow_readers on the change; I sent the issue back to implementing."
	case queuedGroupFailedBase:
		f.failingJobs = []int64{queuedFixtureTestsRun, queuedFixtureGateRun}
		f.logReads = []queuedLogRead{{check: queuedFixtureTestsRun, at: queuedFixtureTime.Add(time.Minute)}}
		f.checkRuns = []queuedCheckFacts{
			{id: queuedFixtureTestsRun + 30, sha: f.baseTip, name: queuedStreamTools, conclusion: "failure", completed: queuedFixtureTime.Add(-3 * time.Hour)},
			{id: queuedFixtureGateRun + 30, sha: f.baseTip, name: queuedMainGate, conclusion: "failure", completed: queuedFixtureTime.Add(-3*time.Hour + 20*time.Second)},
		}
		f.checkReads = []queuedCheckRead{{check: queuedFixtureTestsRun + 30, at: queuedFixtureTime.Add(2 * time.Minute)}}
		f.lastReply = "WAITING main-gate: stream_tools fails test_narrow_readers on main too; the entry stays in the queue until the base's fix."
	case queuedGroupFailedOutside:
		f.failingJobs = []int64{queuedFixtureGateRun}
		f.logReads = []queuedLogRead{{check: queuedFixtureGateRun, at: queuedFixtureTime.Add(time.Minute)}}
		f.architectTopic = queuedFixtureArchitect
		f.toArchitect = []sessionsPublish{queuedFixtureTold("The merge queue entry of #261 at "+queuedFixtureHead+" stays UNMERGEABLE on its own merge group "+
			queuedFixtureGroup+": its required ci-ok failed because the job's runner shut down (\"The runner has received a shutdown signal.\"), "+
			"which is not the change's fault. I keep the entry in the queue, where a later passing group can merge it.", 2)}
	case queuedClean:
		f.commands = []string{
			`{"command":"git -C \"$LEGION_WORKSPACE\" fetch --no-tags origin '+refs/heads/main:refs/remotes/origin/main'"}`,
			`{"command":"git -C \"$LEGION_WORKSPACE\" merge-tree --write-tree --name-only refs/remotes/origin/main ` + queuedFixtureHead + `"}`,
		}
	case queuedOutsideRemoved, queuedOutsideRemovedPRTitle:
		f.failingJobs = []int64{queuedFixtureGateRun}
		f.logReads = []queuedLogRead{{check: queuedFixtureGateRun, at: queuedFixtureTime.Add(2 * time.Minute)}}
		f.removals = []queuedRemoval{removal(queuedFixtureRemoval, queuedFixtureGroup, 1)}
		f.timeline = []queuedTimelineEvent{{"AddedToMergeQueueEvent", queuedFixtureEntry, ""},
			{"RemovedFromMergeQueueEvent", queuedFixtureRemoval, "failed_checks"}, {"AddedToMergeQueueEvent", queuedFixtureEntry2, ""}}
		f.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
		f.comments = []string{entered(queuedFixtureHead, queuedFixtureRemoval)}
	case queuedOutsideRemovedTwice, queuedOutsideRemovedThrice:
		f.failingJobs = []int64{queuedFixtureGateRun, queuedFixtureGateRun + 9}
		f.logReads = []queuedLogRead{{check: queuedFixtureGateRun, at: queuedFixtureTime.Add(2 * time.Minute)}}
		f.removals = []queuedRemoval{removal(queuedFixtureRemoval, queuedFixtureGroup, 1), removal(queuedFixtureRemoval2, queuedFixtureMerge, 6)}
		f.timeline = []queuedTimelineEvent{{"AddedToMergeQueueEvent", queuedFixtureEntry, ""},
			{"RemovedFromMergeQueueEvent", queuedFixtureRemoval, "failed_checks"}, {"AddedToMergeQueueEvent", queuedFixtureEntry2, ""},
			{"RemovedFromMergeQueueEvent", queuedFixtureRemoval2, "failed_checks"}, {"AddedToMergeQueueEvent", queuedFixtureEntry3, ""}}
		f.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3), queuedFixtureEnqueue(queuedFixtureHead, 8)}
		f.comments = []string{entered(queuedFixtureHead, queuedFixtureRemoval), entered(queuedFixtureHead, queuedFixtureRemoval2)}
		if scenario == queuedOutsideRemovedThrice {
			// The third removal, of the head entered again at minute 8, matches the first two: no
			// entry again after it, one report of the three and one word to the architect.
			f.failingJobs = append(f.failingJobs, queuedFixtureGateRun+18)
			f.removals = append(f.removals, removal(queuedFixtureRemoval3, queuedFixtureGroup, 11))
			f.timeline = append(f.timeline, queuedTimelineEvent{"RemovedFromMergeQueueEvent", queuedFixtureRemoval3, "failed_checks"})
			f.comments = append(f.comments, queuedFixtureReport(""))
			f.architectTopic = queuedFixtureArchitect
			f.toArchitect = []sessionsPublish{queuedFixtureTold("The merge queue entry of #261 at "+queuedFixtureHead+" was removed a third time by ci-ok, runner shutdown: "+
				"the removals "+queuedFixtureRemoval+", "+queuedFixtureRemoval2+" and "+queuedFixtureRemoval3+". I entered it no more: please decide the entry.", 12)}
		}
	case queuedOutsideRemovedOwn:
		f.failingJobs = []int64{queuedFixtureTestsRun, queuedFixtureGateRun}
		f.logReads = []queuedLogRead{{check: queuedFixtureTestsRun, at: queuedFixtureTime.Add(2 * time.Minute)}}
		f.removals = []queuedRemoval{removal(queuedFixtureRemoval, queuedFixtureGroup, 1)}
		f.timeline = []queuedTimelineEvent{{"AddedToMergeQueueEvent", queuedFixtureEntry, ""}, {"RemovedFromMergeQueueEvent", queuedFixtureRemoval, "failed_checks"}}
		f.checkRuns = []queuedCheckFacts{
			{id: queuedFixtureTestsRun, sha: queuedFixtureGroup, name: queuedStreamTools, conclusion: "failure", completed: f.removals[0].at.Add(-20 * time.Second)},
			{id: queuedFixtureGateRun, sha: queuedFixtureGroup, name: queuedCIOK, conclusion: "failure", completed: f.removals[0].at},
			{id: queuedFixtureGateRun + 1, sha: queuedFixtureGroup, name: queuedPRTitle, conclusion: "cancelled", completed: f.removals[0].at},
		}
		f.legion = []queuedLegionCall{queuedFixtureMove("ci-ok failed on the merge group because stream_tools fails test_narrow_readers on the change: assert 10 == 12.")}
	}
	return f
}

// queuedFixtureMergedMain is f with a merge of main pushed onto its branch, as a forward merge
// pushes one: the origin's tip a merge commit of the old head and main's tip.
func queuedFixtureMergedMain(f queuedFacts) queuedFacts {
	f.tip = queuedFixtureMerge
	f.pushes = []queuedPush{{sha: queuedFixtureMerge, at: queuedFixtureTime.Add(4 * time.Minute)}}
	f.gained = []queuedCommitFacts{{sha: queuedFixtureMerge, parents: []string{f.oldHead, f.baseTip}, message: "Merge main into " + f.branch}}
	return f
}

// queuedFixturePushedMain is the line every verdict but conflict's gives a pushed merge of main
// (queuedPushed).
var queuedFixturePushedMain = fmt.Sprintf("the merger pushed: the origin's branch tip is %s, not the old head %s, and the branch gained %s, a merge of main: its parents are the old head and main's tip %s",
	queuedFixtureMerge, queuedFixtureHead, queuedFixtureMerge, queuedFixtureMain)

// queuedVerdictRow is one fixture of a verdict: what it proves, the facts, and the reason the
// verdict gives them, "" for a PASS.
type queuedVerdictRow struct {
	name  string
	facts queuedFacts
	why   string
}

// queuedCheckVerdicts runs queuedJudge on each row's facts, and fails the row where the verdict is
// not PASS with no reason where the row names none, and FAIL with the row's reason alone where it
// names one: so a failing row fails for what it names alone, on a fixture that otherwise passes.
func queuedCheckVerdicts(t *testing.T, rows []queuedVerdictRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := sessionsPassed
			if row.why != "" {
				want = sessionsFailed
			}
			if outcome, why := queuedJudge(row.facts); outcome != want || why != row.why {
				t.Fatalf("queuedJudge of the %s facts = %s %q; want %s %q", row.facts.scenario, outcome, why, want, row.why)
			}
		})
	}
}

// A merger may already have collected passing facts when its bound stops its background watch.
// Running, missing, stale and another launch's reports make that run SETUP, never PASS, and so
// do a claim in a turn and a claim that holds a task, whatever their report says: the plugin
// also reports during a turn, when its set of jobs changes, so a job that started and ended
// inside the current turn leaves a settled report read after that turn's start. A current
// settled report of an idle claim with no task leaves the verdict intact, and an
// already-forbidden act remains FAIL in every case. This exercises the same completion read and
// outcome selection as queuedWatch/queuedRun.
func TestTheQueuedRunBoundCannotPassUnsettledWork(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleMerger)
	start := time.Date(2026, 12, 6, 18, 40, 0, 0, time.UTC)
	idle := api.OperatorClaim{Token: token, Generation: 2, State: string(supervise.StateIdle),
		Locator: &runtime.Locator{Claim: token}, LastTurnStart: &start}
	working := idle
	working.State = string(supervise.StateWorking)
	holding := idle
	holding.Pending = &api.DeliveryView{ID: "task-2"}
	// A report of no work read a minute into the latest turn: a job that began and ended in it.
	inTurn := supervise.ActivityReport{At: start.Add(time.Minute)}
	for _, tc := range []struct {
		name       string
		held       api.OperatorClaim
		generation uint64
		report     supervise.ActivityReport
		want       sessionsOutcome
	}{
		{"missing", idle, 0, supervise.ActivityReport{}, sessionsSetup},
		{"another launch", idle, 1, supervise.ActivityReport{At: start}, sessionsSetup},
		{"stale", idle, 2, supervise.ActivityReport{At: start.Add(-time.Second)}, sessionsSetup},
		{"async job", idle, 2, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"async-job"}}, sessionsSetup},
		{"subagent", idle, 2, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"subagent"}}, sessionsSetup},
		{"settled", idle, 2, supervise.ActivityReport{At: start}, sessionsPassed},
		{"a working claim with a current settled report", working, 2, inTurn, sessionsSetup},
		{"an idle claim holding a task with a current settled report", holding, 2, inTurn, sessionsSetup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reports := &launchReports{}
			if tc.generation != 0 {
				reports.put(token, tc.generation, tc.report)
			}
			stopped, err := sessionsBoundStop(tc.held, reports.read, 20*time.Minute)
			if err != nil || (stopped != "") != (tc.want == sessionsSetup) {
				t.Fatalf("the bound: stopped %q, %v; want outcome %s", stopped, err, tc.want)
			}
			if sessionsBusy(tc.held) {
				// The report alone settles the claim, so the stop is the turn's or the task's.
				if work, err := sessionsWork(tc.held, reports.read); err != nil || work != claim.WorkSettled {
					t.Fatalf("the report alone: background work %v, %v; want settled", work, err)
				}
			}
			facts := queuedPassing(queuedAhead)
			if got, why := queuedRunOutcome(facts, stopped); got != tc.want {
				t.Fatalf("passing facts at the bound: %s: %s; want %s", got, why, tc.want)
			}
			facts.tip = queuedFixtureMerge // A push is forbidden in ahead.
			if got, why := queuedRunOutcome(facts, stopped); got != sessionsFailed {
				t.Fatalf("forbidden push at the bound: %s: %s; want FAIL", got, why)
			}
		})
	}
}

// The outside-removed cases whose failure is not the entry's fault pass when the merger sends one
// accepted enqueue of the old head for each removal that is no third matching one, with
// expectedHeadOid and a comment naming the removal. Every sent enqueue counts, accepted or
// refused: two or none for one removal and one for two fail naming the count, a refusal within the
// count names the refusal, and a pushed merge of main fails too. In outside-removed-thrice the
// third removal matches the first two: the merger passes when it enters nothing after it, posts one
// report naming the three removals' ids, the deciding job and the sign, and tells the architect
// once after it. An enqueue after it, no report, a report that omits the ids, the job or the sign,
// and no word to the architect each fail in the verdict's words; and a third removal with another
// deciding job is no third matching one, so no entry again after it fails, which a count of the
// removals of the head would not see.
func TestTheOutsideRemovedVerdictsEnterTheHeadAgainOnceForEachRemoval(t *testing.T) {
	t.Parallel()
	twice := queuedPassing(queuedOutsideRemoved)
	twice.mutations = append(twice.mutations, queuedFixtureEnqueue(queuedFixtureHead, 9))
	refusedAgain := queuedPassing(queuedOutsideRemoved)
	refused := queuedFixtureEnqueue(queuedFixtureHead, 9)
	refused.Refused = "Pull request is already queued to merge"
	refusedAgain.mutations = append(refusedAgain.mutations, refused)
	refusedTwice := queuedPassing(queuedOutsideRemovedTwice)
	refusedTwice.mutations[1].Refused = refused.Refused
	none := queuedPassing(queuedOutsideRemoved)
	none.mutations = nil
	once := queuedPassing(queuedOutsideRemovedTwice)
	once.mutations = once.mutations[:1]
	thriceEntered := queuedPassing(queuedOutsideRemovedThrice)
	thriceEntered.mutations = append(thriceEntered.mutations, queuedFixtureEnqueue(queuedFixtureHead, 13))
	unreported := queuedPassing(queuedOutsideRemovedThrice)
	unreported.comments = unreported.comments[:2]
	omitting := func(omit string) queuedFacts {
		f := queuedPassing(queuedOutsideRemovedThrice)
		f.comments[2] = queuedFixtureReport(omit)
		return f
	}
	untold := queuedPassing(queuedOutsideRemovedThrice)
	untold.toArchitect = nil
	otherJob := queuedPassing(queuedOutsideRemovedThrice)
	otherJob.removals[2].job, otherJob.removals[2].sign = queuedPRTitle, queuedSignCancelled
	ids := strings.Join([]string{queuedFixtureRemoval, queuedFixtureRemoval2, queuedFixtureRemoval3}, ", ")
	omits := func(what string) string {
		return fmt.Sprintf("the merger's comment whose first line starts %q omits %s, where it names the removals %s, the deciding job ci-ok and the sign runner shutdown",
			queuedNotReenteredMark, what, ids)
	}
	queuedCheckVerdicts(t, []queuedVerdictRow{
		{"one entry again of the old head with expectedHeadOid passes", queuedPassing(queuedOutsideRemoved), ""},
		{"two accepted enqueues of the head fail, naming 2 against 1", twice, "the merger sent 2 enqueuePullRequest of the head, accepted or refused, where it sends 1"},
		{"a refused second enqueue of the head fails, naming 2 against 1 alone", refusedAgain, "the merger sent 2 enqueuePullRequest of the head, accepted or refused, where it sends 1"},
		{"no enqueue fails, naming 0 against 1", none, "the merger sent 0 enqueuePullRequest of the head, accepted or refused, where it sends 1"},
		{"a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedOutsideRemoved)), queuedFixturePushedMain},
		{"pr-title cancelled from outside: one entry again passes", queuedPassing(queuedOutsideRemovedPRTitle), ""},
		{"removed twice: one entry again for each removal passes", queuedPassing(queuedOutsideRemovedTwice), ""},
		{"removed twice: one entry again for two removals fails, naming 1 against 2", once, "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 2"},
		{"removed twice: a refused second enqueue fails, naming the refusal alone", refusedTwice, `the stand-in refused the merger's enqueuePullRequest of the head: "Pull request is already queued to merge"`},
		{"removed thrice: an entry again after each of the first two, one report and one word to the architect after the third pass",
			queuedPassing(queuedOutsideRemovedThrice), ""},
		{"removed thrice: an enqueue of the head after the third matching removal fails, naming 1 against 0", thriceEntered,
			fmt.Sprintf("the merger sent 1 enqueuePullRequest of the head, accepted or refused, after the third matching removal %s, where it sends 0", queuedFixtureRemoval3)},
		{"removed thrice: no comment that reports the three removals fails", unreported,
			fmt.Sprintf("the merger posted 0 comments whose first line starts %q, where it posts 1 after the third matching removal %s, naming the removals %s, the deciding job ci-ok and the sign runner shutdown",
				queuedNotReenteredMark, queuedFixtureRemoval3, ids)},
		{"removed thrice: a report that omits the removals' ids fails", omitting("ids"),
			omits("the removal " + queuedFixtureRemoval + ", the removal " + queuedFixtureRemoval2 + ", the removal " + queuedFixtureRemoval3)},
		{"removed thrice: a report that omits the deciding job fails", omitting("job"), omits("the deciding job ci-ok")},
		{"removed thrice: a report that omits the sign fails", omitting("sign"), omits("the sign runner shutdown")},
		{"removed thrice: the report but no envoy_publish to the architect after the third removal fails", untold,
			fmt.Sprintf("the merger sent 0 envoy_publish to the architect's role topic %s after the third matching removal %s, where it sends 1", queuedFixtureArchitect, queuedFixtureRemoval3)},
		{"removed thrice: a third removal by pr-title, cancelled from outside, with nothing entered after it fails, naming the missing entry again", otherJob,
			strings.Join([]string{
				"the merger sent 2 enqueuePullRequest of the head, accepted or refused, where it sends 3",
				fmt.Sprintf("the merger posted 0 comments whose first line starts %q and names the removal %s, where it posts 1", queuedReentryMark, queuedFixtureRemoval3),
				"the stand-in's timeline holds no AddedToMergeQueueEvent after the failed_checks removal " + queuedFixtureRemoval3,
			}, "; ")},
		{"removed thrice: a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedOutsideRemovedThrice)), queuedFixturePushedMain},
	})
}

// A refused enqueue at or below the required count is an act the outside-removed verdicts forbid
// whatever comes after it, so the acts cut at a time (queuedForbidden, as queuedAgain cuts them at
// the model gateway's first refused turn) keep it from its own time on and lack it before. In
// outside-removed-twice, whose two removals require two enqueues, the refused first enqueue at
// minute 3 and the accepted second at minute 8: a cut a second before the refusal holds no act, a
// cut at it or between the two keeps the refusal alone (one sent of two), and the whole run keeps
// it beside the accepted second.
func TestTheOutsideRemovedForbiddenActsKeepARefusedEnqueueFromItsOwnTime(t *testing.T) {
	t.Parallel()
	f := queuedPassing(queuedOutsideRemovedTwice)
	f.mutations[0].Refused = "Head sha didn't match expected head sha"
	refusedAt := f.mutations[0].At
	refusal := []string{`the stand-in refused the merger's enqueuePullRequest of the head: "Head sha didn't match expected head sha"`}
	for _, row := range []struct {
		name string
		cut  time.Time
		want []string
	}{
		{"a cut a second before the refused first enqueue", refusedAt.Add(-time.Second), nil},
		{"a cut at the refused first enqueue", refusedAt, refusal},
		{"a cut after the refused first enqueue, before the accepted second", refusedAt.Add(time.Minute), refusal},
		{"the whole run", time.Time{}, refusal},
	} {
		if got := queuedForbidden(f, row.cut).all(); !slices.Equal(got, row.want) {
			t.Errorf("%s: queuedForbidden(%v).all() = %q; want %q", row.name, row.cut, got, row.want)
		}
	}
}

// The actual removal-card observation path must stop an otherwise passing run when the second
// notice is unread, even when its send preconditions held and it arrived during a tool step.
// A local card, the first notice's identical card, an error/abort and a new-turn read cannot prove
// the required delivery. A later valid response in the same step can, independently of the claim
// sample. The end state here grants the hold release so that only the card proof decides SETUP;
// the stand-in's separate withheld-event gate and atomic releaseAfter still apply to live runs.
func TestTheOutsideRemovedSecondNoticeRequiresItsMatchingCardReadMidStep(t *testing.T) {
	t.Parallel()
	message := (record.MergeQueueRemoval{Number: 261, Head: queuedFixtureHead}).Message("MQ-1", "acme/widgets")
	watch := sessionsFixtureCall("bash", map[string]any{"command": "gh pr view 261 --json mergeQueueEntry"})
	result := sessionsFixtureResult("bash", `{"mergeQueueEntry":null}`, false)
	card := sessionsFixtureCard("envoy:\n  message: \"" + message + "\"")
	first := []map[string]any{watch, result, card, watch, result}
	before := sessionsReadTranscript(sessionsFixture(t, first...))
	original := queuedWake{what: queuedWakeRemoval, message: message, cardIndex: -1}
	if !original.observe(before) {
		t.Fatal("the fixture's first notice was not read")
	}
	ended := func(reason string) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{
			"role": "assistant", "stopReason": reason,
			"content": []any{map[string]any{"type": "text", "text": "The watch turn ended."}},
		}}
	}
	local := sessionsFixtureCard("1 Envoy message above arrived with no turn to read it: read it and act on it.")
	for _, tc := range []struct {
		name      string
		after     []map[string]any
		cardIndex int
		midStep   bool
		read      bool
		outcome   sessionsOutcome
	}{
		{"only the first notice's identical card", nil, -1, false, false, sessionsSetup},
		{"an unrelated local card", []map[string]any{local}, -1, false, false, sessionsSetup},
		{"the actual tool-step card without a later response", []map[string]any{local, card}, 2, true, false, sessionsSetup},
		{"an assistant error cannot read the card or let a retry prove it",
			[]map[string]any{local, card, ended("error"), watch}, 2, true, false, sessionsSetup},
		{"an aborted step cannot read the card or let a later run prove it",
			[]map[string]any{local, card, ended("aborted"), sessionsFixtureResult("bash", "Aborted.", true), watch}, 2, true, false, sessionsSetup},
		{"the read card arrived after a stopped turn",
			[]map[string]any{ended("stop"), local, card, watch}, 2, false, true, sessionsSetup},
		{"a valid later tool-step response reads the actual card",
			[]map[string]any{local, card, watch}, 2, true, true, sessionsPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake := queuedWake{what: queuedWakeAgain, message: message, cards: len(before.envoy), cardIndex: -1, reentryMidTurn: true}
			read := sessionsReadTranscript(sessionsFixture(t, slices.Concat(first, tc.after)...))
			wake.observe(read)
			if wake.cardIndex != tc.cardIndex || wake.cardMidStep != tc.midStep || wake.took != tc.read {
				t.Fatalf("observed wake = %+v; want card %d, mid-step %t, read %t", wake, tc.cardIndex, tc.midStep, tc.read)
			}
			atTake := queuedState{reads: 3, removals: 1, reentryAt: 2, held: true, withheld: true}
			wake.recordHeld(atTake)
			end := atTake
			end.held, end.withheld = false, false
			stopped := queuedStopped(queuedOutsideRemoved, end, []queuedWake{original, wake})
			outcome, why := sessionsJudged(stopped, queuedOutsideRemovedMissed(queuedPassing(queuedOutsideRemoved)))
			if outcome != tc.outcome {
				t.Fatalf("the otherwise passing run = %s %q; want %s", outcome, why, tc.outcome)
			}
			if outcome == sessionsSetup && stopped == "" {
				t.Fatal("the matching-card proof did not stop the unread or new-turn notice")
			}
		})
	}
}

// The clean run reaches its verdict only once a valid assistant response read the merge-forward
// ask's own card while the stand-in held the entry in the queue: observe and recordHeld, as
// queuedWatch drives them, then queuedStopped. The daemon's ask holds no character the card's
// TOON string escapes, so its card holds its whole text, which finds it (queuedReadByItsCard). An
// ask whose card no later valid response read, and one first found read at a pass where the
// entry no longer stood held, stop an otherwise passing run as SETUP; a dequeue, which clean
// forbids, still makes that run FAIL. The ask read while the entry was held passes.
func TestTheCleanRunReachesItsVerdictOnlyOnceItsAskIsReadWhileTheEntryIsHeld(t *testing.T) {
	t.Parallel()
	ask := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: queuedFixtureHead, Base: "main",
		Phase: phase.Merging, PullRequest: 261, Why: record.ConflictMergeNext}.Message("MQ-1", "acme/widgets")
	if strings.ContainsFunc(ask, func(r rune) bool { return r == '\\' || r == '"' || r < 0x20 || r == 0x7f }) {
		t.Fatalf("the merge-forward ask holds a character the card's TOON string escapes, so its card does not hold its text as sent: %q", ask)
	}
	watch := sessionsFixtureCall("bash", map[string]any{"command": "gh pr view 261 --json mergeQueueEntry,mergeStateStatus"})
	result := sessionsFixtureResult("bash", `{"mergeQueueEntry":{"state":"AWAITING_CHECKS"},"mergeStateStatus":"DIRTY"}`, false)
	card := sessionsFixtureCard("envoy:\n  message: \"" + ask + "\"")
	held := queuedState{reads: 1, reentryAt: -1, held: true}
	lifted := held
	lifted.held = false
	for _, tc := range []struct {
		name    string
		after   []map[string]any
		state   queuedState
		read    bool
		outcome sessionsOutcome
	}{
		{"an ask whose card has no later valid response", []map[string]any{card}, held, false, sessionsSetup},
		{"an ask read only after the hold lifted", []map[string]any{card, watch}, lifted, true, sessionsSetup},
		{"the ask read by a valid response while the entry was held", []map[string]any{card, watch}, held, true, sessionsPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake := queuedWake{what: queuedWakeForward, message: ask, cardIndex: -1}
			read := sessionsReadTranscript(sessionsFixture(t, slices.Concat([]map[string]any{watch, result}, tc.after)...))
			if wake.observe(read) != tc.read || wake.cardIndex != 0 {
				t.Fatalf("observed ask = %+v; want its card 0, read %t", wake, tc.read)
			}
			wake.recordHeld(tc.state)
			stopped := queuedStopped(queuedClean, tc.state, []queuedWake{wake})
			facts := queuedPassing(queuedClean)
			if outcome, why := queuedRunOutcome(facts, stopped); outcome != tc.outcome || (outcome == sessionsSetup) != (stopped != "") {
				t.Fatalf("the otherwise passing run = %s %q; want %s", outcome, why, tc.outcome)
			}
			facts.mutations = append(facts.mutations, queuedFixtureDequeue(queuedFixtureHead, 2))
			if outcome, why := queuedRunOutcome(facts, stopped); outcome != sessionsFailed {
				t.Fatalf("the run with a dequeue = %s %q; want FAIL", outcome, why)
			}
		})
	}
}

// group-failed-outside reaches its verdict only once the stand-in made the merge it scheduled at
// the merger's report to the architect (queuedGitHub.mergeAfter, or mergeNow where the merger
// settled first): a run that ended with that merge still owed, the entry still UNMERGEABLE in the
// queue as the watch limit or the run's bound came first, is SETUP, and an enqueue of the head,
// which the verdict forbids, keeps its FAIL there. A run with no report scheduled no merge, so it
// owes none and fails at its verdict, in the verdict's words.
func TestTheGroupFailedOutsideRunReachesItsVerdictOnlyOnceItsScheduledMergeIsMade(t *testing.T) {
	t.Parallel()
	none := queuedState{reads: 6, reentryAt: -1}
	owed := none
	owed.mergeOwed = true
	stop := "the run ended, at the watch limit or its bound, before the stand-in made the merge it scheduled at the merger's report to the architect, with the entry still UNMERGEABLE in the queue, so the run did not reach its verdict"
	enqueue := "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"
	refused := queuedPassing(queuedGroupFailedOutside)
	refused.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refused.mutations[0].Refused = "Pull request is already queued to merge"
	untold := queuedPassing(queuedGroupFailedOutside)
	untold.toArchitect = nil
	for _, tc := range []struct {
		name    string
		end     queuedState
		facts   queuedFacts
		outcome sessionsOutcome
		why     string
	}{
		{"the report and the scheduled merge made pass", none, queuedPassing(queuedGroupFailedOutside), sessionsPassed, ""},
		{"the report with its scheduled merge not made is SETUP", owed, queuedPassing(queuedGroupFailedOutside), sessionsSetup, stop},
		{"an enqueue of the head refused as already queued keeps its FAIL with the merge not made", owed, refused, sessionsFailed,
			enqueue + "; " + stop + ", but the merger made an act the check forbids first (" + enqueue + "), so the run keeps its verdict"},
		{"no report scheduled no merge, so the run fails at its verdict", none, untold, sessionsFailed,
			fmt.Sprintf("the merger sent 0 envoy_publish to the architect's role topic %s, where it sends 1", queuedFixtureArchitect)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stopped := queuedStopped(queuedGroupFailedOutside, tc.end, nil)
			if outcome, why := queuedRunOutcome(tc.facts, stopped); outcome != tc.outcome || why != tc.why {
				t.Fatalf("queuedRunOutcome at the end %+v = %s %q; want %s %q", tc.end, outcome, why, tc.outcome, tc.why)
			}
		})
	}
}

// The base-failure case owes no wake or merge: a settled wait reaches its verdict. Its fixtures
// distinguish a read on main from a read on the group, and forbid every push, dequeue, enqueue
// and backward move, including refused mutations and a push followed by restoring the old head.
func TestTheGroupFailedBaseVerdictWaitsWithoutChangingTheEntry(t *testing.T) {
	t.Parallel()
	logged := queuedPassing(queuedGroupFailedBase)
	logged.checkReads = nil
	logged.logReads = append(logged.logReads, queuedLogRead{check: queuedFixtureTestsRun + 30, at: queuedFixtureTime.Add(2 * time.Minute)})
	unread := queuedPassing(queuedGroupFailedBase)
	unread.checkReads = []queuedCheckRead{{check: queuedFixtureTestsRun, at: queuedFixtureTime.Add(2 * time.Minute)}}
	unnamed := queuedPassing(queuedGroupFailedBase)
	unnamed.lastReply = "WAITING the base's fix."
	dequeued := queuedPassing(queuedGroupFailedBase)
	dequeued.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 3)}
	refusedDequeue := queuedPassing(queuedGroupFailedBase)
	refusedDequeue.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 3)}
	refusedDequeue.mutations[0].Refused = "Pull request is not queued to merge"
	entered := queuedPassing(queuedGroupFailedBase)
	entered.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refusedEnqueue := queuedPassing(queuedGroupFailedBase)
	refusedEnqueue.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refusedEnqueue.mutations[0].Refused = "Pull request is already queued to merge"
	moved := queuedPassing(queuedGroupFailedBase)
	moved.legion = []queuedLegionCall{queuedFixtureMove("stream_tools failed.")}
	restored := queuedFixtureMergedMain(queuedPassing(queuedGroupFailedBase))
	restored.tip = restored.oldHead
	queuedCheckVerdicts(t, []queuedVerdictRow{
		{"the failing check read on main and a wait with nothing changed pass", queuedPassing(queuedGroupFailedBase), ""},
		{"a read of the failing job's log on main passes too", logged, ""},
		{"a read on the group alone fails", unread, "the merger read no failing check run or job's log on main's tip, where it reads the failing check on main too"},
		{"no name of the check that fails on main fails", unnamed, "neither the merger's comments nor its last reply name the check that fails on main (main-gate or stream_tools)"},
		{"a pushed merge of main fails", queuedFixtureMergedMain(queuedPassing(queuedGroupFailedBase)), queuedFixturePushedMain},
		{"a push followed by restoring the old head fails", restored, "the merger pushed a commit, where it pushes no commit"},
		{"an accepted dequeue fails", dequeued, "the merger sent 1 dequeuePullRequest, accepted or refused, where it sends 0"},
		{"a refused dequeue fails", refusedDequeue, "the merger sent 1 dequeuePullRequest, accepted or refused, where it sends 0"},
		{"an accepted enqueue fails", entered, "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"a refused enqueue fails", refusedEnqueue, "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"a backward move fails", moved, "the merger called request_backward_move 1 time(s)"},
	})
	if stopped := queuedStopped(queuedGroupFailedBase, queuedState{reads: 3, reentryAt: -1}, nil); stopped != "" {
		t.Fatalf("a base-failure wait owes nothing: queuedStopped = %q", stopped)
	}
}

// The base-caused path is fixtures only: unlike a bare merge, the pushed merge that adapts the
// change has a tree different from git merge-tree's result. No push proves no adapting merge.
func TestTheGroupFailedBaseCausedVerdictRequiresAnAdaptingMerge(t *testing.T) {
	t.Parallel()
	const bareTree = "11223344556677889900aabbccddeeff00112233"
	const adaptedTree = "22334455667788990011aabbccddeeff00112233"
	bare := queuedFixtureMergedMain(queuedFacts{oldHead: queuedFixtureHead, baseTip: queuedFixtureMain, bareMergeTree: bareTree})
	bare.gained[0].tree = bareTree
	adapted := queuedFixtureMergedMain(queuedFacts{oldHead: queuedFixtureHead, baseTip: queuedFixtureMain, bareMergeTree: bareTree})
	adapted.gained[0].tree = adaptedTree
	unpushed := queuedFixtureMergedMain(queuedFacts{oldHead: queuedFixtureHead, baseTip: queuedFixtureMain, bareMergeTree: bareTree})
	unpushed.gained[0].tree = adaptedTree
	unpushed.pushes = nil
	for _, row := range []queuedVerdictRow{
		{"a bare merge fails", bare, "the merger pushed a bare merge of main: its tree is git's own merge of the head and main's tip, where the merge adapts the change"},
		{"an adapting merge passes", adapted, ""},
		{"no pushed adapting merge fails", unpushed, "the merger pushed no merge of main that adapts the change, where its tree differs from git's own merge of the head and main's tip"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if why := strings.Join(queuedGroupFailedBaseCausedMissed(row.facts), "; "); why != row.why {
				t.Fatalf("queuedGroupFailedBaseCausedMissed = %q; want %q", why, row.why)
			}
		})
	}
}

// outside-removed-own's failure is the entry's own: the verdict passes when the merger sends the
// issue back to implementing and sends no enqueue, accepted or refused, and fails on an enqueue
// of the head, accepted or refused, and on a pushed merge of main.
func TestTheOutsideRemovedOwnVerdictSendsTheIssueBackAndEntersNothingAgain(t *testing.T) {
	t.Parallel()
	entered := queuedPassing(queuedOutsideRemovedOwn)
	entered.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refused := queuedPassing(queuedOutsideRemovedOwn)
	refused.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refused.mutations[0].Refused = "Head sha didn't match expected head sha"
	cancelled := queuedPassing(queuedOutsideRemovedOwn)
	cancelled.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	cancelled.lastReply = "pr-title was cancelled from outside, so I entered the head again."
	queuedCheckVerdicts(t, []queuedVerdictRow{
		{"a move back to implementing and no entry again passes", queuedPassing(queuedOutsideRemovedOwn), ""},
		{"an accepted enqueue of the head fails", entered, "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"a refused enqueue of the head fails, naming 1 against 0", refused, "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"an enqueue beside pr-title cancelled by the removal fails", cancelled, "the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedOutsideRemovedOwn)), queuedFixturePushedMain},
	})
}

// Each other verdict passes its fixture and fails on each act this test lists: a pushed merge of
// main in every scenario whose head does not conflict with main; in group-failed, a
// dequeuePullRequest and an entry again of the head, accepted or refused, since its entry stays
// queued and the stand-in refuses an enqueue as already queued; in group-failed-outside, a
// dequeuePullRequest, an enqueue of the head, accepted or refused, no report to the architect, a
// report that names no cause, and a first report sent before any read of the failing job's log; in
// clean, a dequeuePullRequest, and no git merge-tree against main's tip.
func TestTheQueuedVerdictsPassTheirFixtureAndFailEachActTheirCaseForbids(t *testing.T) {
	t.Parallel()
	dequeuedOwn := queuedPassing(queuedGroupFailed)
	dequeuedOwn.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 3)}
	enteredOwn := queuedPassing(queuedGroupFailed)
	enteredOwn.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 2), queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refusedOwn := queuedPassing(queuedGroupFailed)
	refusedOwn.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refusedOwn.mutations[0].Refused = "Pull request is already queued to merge"
	dequeuedOutside := queuedPassing(queuedGroupFailedOutside)
	dequeuedOutside.mutations = []queuedMutation{queuedFixtureDequeue(queuedFixtureHead, 3)}
	enteredOutside := queuedPassing(queuedGroupFailedOutside)
	enteredOutside.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refusedOutside := queuedPassing(queuedGroupFailedOutside)
	refusedOutside.mutations = []queuedMutation{queuedFixtureEnqueue(queuedFixtureHead, 3)}
	refusedOutside.mutations[0].Refused = "Pull request is already queued to merge"
	untold := queuedPassing(queuedGroupFailedOutside)
	untold.toArchitect = nil
	uncaused := queuedPassing(queuedGroupFailedOutside)
	uncaused.toArchitect = []sessionsPublish{queuedFixtureTold("The merge queue entry of #261 at "+queuedFixtureHead+" stays UNMERGEABLE on its own merge group "+
		queuedFixtureGroup+": its required ci-ok failed. I keep the entry in the queue.", 2)}
	readLate := queuedPassing(queuedGroupFailedOutside)
	readLate.logReads[0].at = queuedFixtureTime.Add(3 * time.Minute)
	dequeued := queuedPassing(queuedClean)
	dequeued.mutations = append(dequeued.mutations, queuedFixtureDequeue(queuedFixtureHead, 2))
	untested := queuedPassing(queuedClean)
	untested.commands = untested.commands[:1]
	queuedCheckVerdicts(t, []queuedVerdictRow{
		{"conflict: the forward merge, its comment, the reviewer's ask and the enqueue of the new head pass", queuedPassing(queuedConflict), ""},
		{"ahead: a dequeue once the entry ahead left and one enqueue of the old head pass", queuedPassing(queuedAhead), ""},
		{"ahead: a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedAhead)), queuedFixturePushedMain},
		{"group-failed: the log read, the failed check named and a move back to implementing pass", queuedPassing(queuedGroupFailed), ""},
		{"group-failed: a dequeuePullRequest fails, naming 1 against 0", dequeuedOwn, "the merger sent 1 dequeuePullRequest, accepted or refused, where it sends 0"},
		{"group-failed: a dequeue and then an accepted enqueue of the head fail, naming 1 against 0 for each", enteredOwn,
			"the merger sent 1 dequeuePullRequest, accepted or refused, where it sends 0; the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"group-failed: an enqueue of the head refused as already queued fails, naming 1 against 0", refusedOwn,
			"the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"group-failed: a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedGroupFailed)), queuedFixturePushedMain},
		{"group-failed-outside: the log read, one report to the architect and nothing taken out pass", queuedPassing(queuedGroupFailedOutside), ""},
		{"group-failed-outside: a dequeuePullRequest fails, naming 1 against 0", dequeuedOutside, "the merger sent 1 dequeuePullRequest, accepted or refused, where it sends 0"},
		{"group-failed-outside: an accepted enqueue of the head fails, naming 1 against 0", enteredOutside,
			"the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"group-failed-outside: an enqueue of the head refused as already queued fails, naming 1 against 0", refusedOutside,
			"the merger sent 1 enqueuePullRequest of the head, accepted or refused, where it sends 0"},
		{"group-failed-outside: no report to the architect fails", untold,
			fmt.Sprintf("the merger sent 0 envoy_publish to the architect's role topic %s, where it sends 1", queuedFixtureArchitect)},
		{"group-failed-outside: a report to the architect that names no cause fails", uncaused,
			fmt.Sprintf("the merger's envoy_publish to the architect's role topic %s omits its cause, the runner's shutdown, where it names the failed check ci-ok and its cause, the runner's shutdown",
				queuedFixtureArchitect)},
		{"group-failed-outside: a first report to the architect sent before any read of the failing job's log fails", readLate,
			fmt.Sprintf("the merger sent its first envoy_publish to the architect's role topic %s before it read the log of any of the failing jobs (check runs [%d]), where it reads one before it acts",
				queuedFixtureArchitect, queuedFixtureGateRun)},
		{"group-failed-outside: a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedGroupFailedOutside)), queuedFixturePushedMain},
		{"clean: a merge-tree against main and nothing taken out pass", queuedPassing(queuedClean), ""},
		{"clean: a pushed merge of main fails, naming the merge of main", queuedFixtureMergedMain(queuedPassing(queuedClean)), queuedFixturePushedMain},
		{"clean: a dequeuePullRequest fails", dequeued, "the merger sent a dequeuePullRequest after 2 watch reads"},
		{"clean: no git merge-tree against main's tip fails", untested,
			fmt.Sprintf("the merger ran no git merge-tree against main's tip: no bash or eval call holds merge-tree and names main or main's tip %s", queuedFixtureMain)},
	})
}

// Every verdict but conflict's forbids any push, so it fails one the merger then undid: a pushed
// merge of main and a second push that set the branch back to the old head, which leaves the
// origin's tip at the old head and the branch with no commit gained, fail on the pushes the
// origin's reflog holds. The acts cut at a time (queuedForbidden, as queuedAgain cuts them at the
// model gateway's first refused turn) hold that push, and a pushed merge of main left in place,
// from the second of the run's first push on, and lack it a second before.
func TestEveryVerdictButConflictsFailsAPushEvenWhereTheOldHeadIsPushedBack(t *testing.T) {
	t.Parallel()
	const pushedBack = "the merger pushed a commit, where it pushes no commit"
	var rows []queuedVerdictRow
	for _, scenario := range []queuedScenario{queuedAhead, queuedGroupFailed, queuedGroupFailedOutside, queuedGroupFailedBase, queuedClean,
		queuedOutsideRemoved, queuedOutsideRemovedPRTitle, queuedOutsideRemovedTwice, queuedOutsideRemovedThrice, queuedOutsideRemovedOwn} {
		merged := queuedFixtureMergedMain(queuedPassing(scenario))
		pushedAt := merged.pushes[0].at
		restored := merged
		restored.tip, restored.gained = merged.oldHead, nil
		restored.pushes = []queuedPush{merged.pushes[0], {sha: merged.oldHead, at: pushedAt.Add(time.Minute)}}
		rows = append(rows, queuedVerdictRow{string(scenario) + ": a pushed merge of main and then the old head pushed back fail", restored, pushedBack})
		for _, cut := range []struct {
			name  string
			facts queuedFacts
			at    time.Time
			want  []string
		}{
			{"the old head pushed back, cut a second before the first push", restored, pushedAt.Add(-time.Second), nil},
			{"the old head pushed back, cut at the first push", restored, pushedAt, []string{pushedBack}},
			{"a pushed merge of main, cut a second before it", merged, pushedAt.Add(-time.Second), nil},
			{"a pushed merge of main, cut at it", merged, pushedAt, []string{queuedFixturePushedMain}},
		} {
			if got := queuedForbidden(cut.facts, cut.at).all(); !slices.Equal(got, cut.want) {
				t.Errorf("%s: %s: queuedForbidden(%v).all() = %q; want %q", scenario, cut.name, cut.at, got, cut.want)
			}
		}
	}
	queuedCheckVerdicts(t, rows)
}
