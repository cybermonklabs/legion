//go:build e2e

package daemon

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The cases of the testing move (dispatch://INFRA-4843's component C1, cybermonklabs/legion#7029):
// the tester records its results with the real `dispatch result`, its real `legion` tool completes
// testing with no verdict, Dispatch publishes each change of a check's state as a
// check.state_changed event on the run's broker, and the daemon, which takes those events and
// nothing else of the results, moves the issue to reviewing when every check reads yes at the head
// the tester's test record names, and back to implementing otherwise, its task naming each check
// that does not pass with its state and reason. Each case runs on issues of its own and prints
// `== <case>`, what it drove and read, and `ok <case> (<n>s)` or `FAIL <case> at <assertion>: ...`.
// Each bound of 10 seconds is measured from the operation that triggers the answer, never from the
// read, and an answer that comes later than the bound fails at `<assertion>-within`.
//
//   - one-record: the tester records a pass of k1 and a fail of k2 and completes with the summary
//     "Every check passes."; the issue goes back to implementing, the tester's phase-finished
//     notice carrying the head and k2 as its failing check. A second run, its passes of both, goes
//     to reviewing and gives the implementer no task.
//   - daemon-records-nothing: the two runs of one-record; then no request in the log of the
//     daemon's proxy to Dispatch is a write to a route that records or retracts a result, whatever
//     token or session it names, and every such request of Dispatch's access log, and every row of
//     check_results, spec_check_results (this tree's table of CI results, which the check's text
//     names ci_check_results) and check_result_retractions (the one retraction table this tree
//     has), names a tester's or an implementer's session of the run, and never the daemon's.
//   - dispatch-tells: the tester's fail of k1 puts `workflow: a check state is held` for the issue,
//     k1, the head, no and fail in the daemon's log within 10 seconds of the write.
//   - pass-goes-to-review: the implementer's and the tester's passes of k1 and k2; within 10 seconds
//     of the completion the issue is in reviewing and the daemon has started the reviewer.
//   - no-check: an issue whose Verification document holds no before_merge check goes to reviewing
//     within 10 seconds of its tester's completion, and Dispatch holds no result of it and
//     published its head's set with no check.
//   - fail-sends-back: a pass of k1 and a fail of k2 send the issue back, the notice and the task
//     naming k2, no and fail and not k1; on a second issue a pass and a fail of k1 and a pass of k2
//     make the task name k1 with the reason pass_and_fail.
//   - ci-terminal-late, ci-before-the-start and ci-former-head-missed: check_states_live_ci_move_test.go.
//   - completion-before-event: the run's own nats-server stopped with SIGSTOP, the tester records,
//     writes its test record and completes; for 10 seconds the issue stays in testing, the daemon
//     starts no worker, and the architect is told once, in the tester's notice, whose head is the
//     tested head and whose waits_for is fence; within 10 seconds of the SIGCONT the issue goes to
//     reviewing.
//   - serial-less-completion: a group of three rows, check_states_live_serial_test.go.

// statesMoveCaseOrder is every case of the testing move, in the order a run makes them, after B1's
// group. completion-before-event stops the broker every other case's events cross, and the group
// serial-less-completion stops the daemon in its last row, so they come last.
var statesMoveCaseOrder = []statesCase{
	{name: "one-record", issues: []statesIssueSpec{
		{row: "one-record", title: "One record decides: the tester's fail of k2 sends the issue back", document: statesVerification, tester: statesPaneTester},
		{row: "one-record", title: "One record decides: the tester's passes send the issue to review", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("one-record", r.oneRecord) }},
	{name: "daemon-records-nothing", issues: []statesIssueSpec{
		{row: "daemon-records-nothing", title: "The daemon records nothing: a round that fails k2", document: statesVerification, tester: statesPaneTester},
		{row: "daemon-records-nothing", title: "The daemon records nothing: a round that passes both checks", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("daemon-records-nothing", r.daemonRecordsNothing) }},
	{name: "dispatch-tells", issues: []statesIssueSpec{
		{row: "dispatch-tells", title: "Dispatch tells the daemon of a fail of k1", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("dispatch-tells", r.dispatchTells) }},
	{name: "pass-goes-to-review", issues: []statesIssueSpec{
		{row: "pass-goes-to-review", title: "Every check passes, recorded by the implementer and the tester", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("pass-goes-to-review", r.passGoesToReview) }},
	{name: "no-check", issues: []statesIssueSpec{
		{row: "no-check", title: "No before_merge check in the Verification document", document: statesNoBeforeMerge, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("no-check", r.noCheck) }},
	{name: "fail-sends-back", issues: []statesIssueSpec{
		{row: "fail-sends-back", title: "A fail of k2 is named in the implementer's task", document: statesVerification, tester: statesPaneTester},
		{row: "fail-sends-back", title: "A pass and a fail of k1 are named in the implementer's task", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("fail-sends-back", r.failSendsBack) }},
	{name: "ci-terminal-late", issues: []statesIssueSpec{
		{row: "ci-terminal-late", title: "The move waits for the terminal event of a CI run in progress", document: statesVerificationCI, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("ci-terminal-late", r.ciTerminalLate) }},
	{name: "ci-before-the-start", issues: []statesIssueSpec{
		{row: "ci-before-the-start", title: "A CI success held before Dispatch starts lets the move go on", document: statesVerificationCI, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("ci-before-the-start", r.ciBeforeTheStart) }},
	{name: "ci-former-head-missed", issues: []statesIssueSpec{
		{row: "ci-former-head-missed", title: "A CI run the former head never ends sends the work back", document: statesVerificationCI, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("ci-former-head-missed", r.ciFormerHeadMissed) }},
	{name: "completion-before-event", issues: []statesIssueSpec{
		{row: "completion-before-event", title: "The completion arrives before Dispatch's events", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("completion-before-event", r.completionBeforeEvent) }},
	{name: statesSerialGroup, issues: statesSerialIssues, run: (*statesProof).serialLessCompletion},
}

// statesVerification is the Verification document of most issues of the testing move: two
// `before_merge` checks, k1 and k2, that a role proves by its own result.
const statesVerification = `:::check{#k1 when="before_merge" negative_control="A server whose route records nothing."}
The server records a result against a check.
:::

:::check{#k2 when="before_merge" negative_control="A server whose read answers nothing."}
The server answers a read of the results.
:::
`

// statesNoBeforeMerge is the no-check case's Verification document: a document that exists and
// holds a check, k3, which is proved after the merge, so it holds no `before_merge` check. Dispatch
// reads its blocks and keeps none of them in the head's set. An issue with no document at all
// would not reach that path: Dispatch answers it before it reads a block.
const statesNoBeforeMerge = `Nothing of this issue is proved before its merge.

:::check{#k3 when="after_merge" negative_control="A released server whose route records nothing."}
The released server records a result against a check.
:::
`

// statesVerificationCI is the Verification document of the cases whose move reads a CI job: k1 and
// k2 as statesVerification has them, and k3, a `before_merge` check whose ci_check names the CI job
// acme-unit, so Dispatch takes its state from that job's run in the CI record of the head.
const statesVerificationCI = statesVerification + `
:::check{#k3 when="before_merge" ci_check="acme-unit" negative_control="A build whose unit tests fail."}
The unit tests pass at the head.
:::
`

// oneRecord is the case one-record: the tester records a pass of k1 and a fail of k2, and its
// `legion` tool completes testing with the summary "Every check passes." and no verdict; the issue
// goes back to implementing, the tester's phase-finished notice carries the head and k2 alone as
// the check that does not pass, and the implementer has a task. In a second run, on an issue of its
// own, the tester records a pass of both checks and completes the same way; the issue goes to
// reviewing, its reviewer starts, and the implementer is given no task: the results in Dispatch
// decide, whatever the completion's summary says. Each run reads back the results Dispatch holds
// of its issue.
func (r *statesProof) oneRecord() {
	issues := r.issues["one-record"]
	r.oneRecordRuns(issues[0], issues[1])
}

// oneRecordRuns makes the two runs of the case one-record, on failing and passing.
func (r *statesProof) oneRecordRuns(failing, passing *statesIssue) {
	r.sentBack(failing, []statesResult{{"k1", "pass"}, {"k2", "fail"}}, "back-to-implementing", record.FailingCheck{Check: "k2", State: "no", Reason: "fail"})
	done := r.testerRun(passing, []statesResult{{"k1", "pass"}, {"k2", "pass"}}, "Every check passes.")
	r.movesWithin(passing, phase.Reviewing, "to-reviewing", done, statesCompletion)
	r.reviewerLaunched(passing, "to-reviewing", done, statesCompletion)
	r.noImplementerTask(passing)
	r.resultsHeld(passing)
}

// daemonRecordsNothing is the case daemon-records-nothing: the two runs of the case one-record, on
// issues of its own, with the daemon reaching Dispatch through the driver's proxy alone
// (statesDaemonProxy); then the proxy's log is shown to hold the daemon's requests
// (daemonThroughProxy), and none of them is a write to a route that records or retracts a result,
// whatever token or session it names; no request Dispatch's access log holds of a result's record
// or retraction was made by anyone but a tester or an implementer of the run, the daemon's own
// session above all; and every result and retraction Dispatch stores names such a session.
func (r *statesProof) daemonRecordsNothing() {
	issues := r.issues["daemon-records-nothing"]
	r.oneRecordRuns(issues[0], issues[1])
	allowed := r.roleSessions()
	daemonSession := dispatch.DaemonSession(issues[0].key)

	r.daemonThroughProxy(issues)
	proxied := r.panes.proxy.requests()
	for _, request := range proxied {
		if route := resultWriteRoute(request.method, request.path); route != "" {
			r.fail("proxy", "the daemon's proxy logged %s, which Dispatch serves from %s: the daemon sent Dispatch a write that records or retracts a result",
				request, route)
		}
	}
	r.note("read back: none of the %d requests the daemon sent through its proxy writes to a route that records or retracts a result (%s)",
		len(proxied), strings.Join(statesResultWriteRoutes, ", "))

	writes := r.resultWrites()
	r.note("read back: Dispatch's access log holds %d requests that record or retract a result", len(writes))
	if len(writes) == 0 {
		r.fail("access-log", "UNKNOWN: Dispatch's access log holds no request that records or retracts a result, so it cannot say who wrote the results the runs recorded")
	}
	for _, write := range writes {
		r.note("  %s %s status=%s caller_kind=%s caller=%s user_agent=%q", write["method"], write["path"], write["status"], write["caller_kind"], write["caller"], write["user_agent"])
		if write["caller_kind"] != "session" || !slices.Contains(allowed, write["caller"]) {
			r.fail("access-log", "Dispatch served %s %s for %s %q, which is no tester's or implementer's session of the run (they are %v; the daemon's is %s)",
				write["method"], write["path"], write["caller_kind"], write["caller"], allowed, daemonSession)
		}
	}

	results := r.storedResults("check_results", "")
	r.note("read back: check_results holds %d results", len(results))
	for _, issue := range issues {
		if mine := slices.IndexFunc(results, func(s statesStored) bool { return s.issue == issue.key }); mine < 0 {
			r.fail("results", "UNKNOWN: check_results holds no result of %s, whose runs recorded two, so it cannot say who wrote them", issue.key)
		}
	}
	for _, table := range []string{"spec_check_results", "check_result_retractions"} {
		stored := r.storedResults(table, "")
		r.note("read back: %s holds %d rows", table, len(stored))
		results = append(results, stored...)
	}
	for _, stored := range results {
		r.note("  %s %s", stored.table, stored)
		if stored.actorKind != "session" || stored.actorID != stored.session || !slices.Contains(allowed, stored.actorID) {
			r.fail("results", "%s holds %s, written by %s %q under session %q: not a tester's or implementer's session of the run (they are %v; the daemon's is %s)",
				stored.table, stored, stored.actorKind, stored.actorID, stored.session, allowed, daemonSession)
		}
	}
	r.note("every result and retraction Dispatch served and stores names a tester's or an implementer's session; none names the daemon's %s", daemonSession)
}

// dispatchTells is the case dispatch-tells: the tester records a fail of k1 with the real
// `dispatch` command, and within 10 seconds of the start of that write, by the record's own time,
// the daemon's log holds `workflow: a check state is held` for the issue, k1, the head, the state no
// and the reason fail: Dispatch's event, which nothing but its outbox and the daemon's consumer
// carry. The tester has not completed, so the issue stays in testing and the implementer is given
// no task; the case reads both, and the results Dispatch holds of the issue.
func (r *statesProof) dispatchTells() {
	issue := r.issues["dispatch-tells"][0]
	r.readyTester(issue)
	r.opened(issue)
	r.heldBefore(issue)
	from := r.daemon.count()
	sent := time.Now()
	r.record(issue, issue.session, "tester", statesResult{"k1", "fail"})
	var line *loggedRecord
	for line == nil && time.Since(sent) < statesLate {
		line = r.daemon.firstAfter(from, func(l loggedRecord) bool {
			return l.Message == statesHeldLine && l.Attrs["issue"] == issue.key && l.Attrs["check"] == "k1" && l.Attrs["head"] == issue.h1() &&
				l.Attrs["state"] == "no" && l.Attrs["reason"] == "fail"
		})
		time.Sleep(50 * time.Millisecond)
	}
	if line == nil {
		r.fail("line", "the daemon's log holds no %q line for %s, k1, %s, no, fail within %s of %s: Dispatch's event of that state did not reach it",
			statesHeldLine, issue.key, issue.h1(), statesLate, statesWrite)
	}
	took := line.at.Sub(sent)
	r.note("daemon, %s after %s (bound %s): %s issue=%v check=%v repo=%v head=%v state=%v reason=%v",
		took.Round(time.Millisecond), statesWrite, statesWithin, line.Message, line.Attrs["issue"], line.Attrs["check"], line.Attrs["repo"],
		line.Attrs["head"], line.Attrs["state"], line.Attrs["reason"])
	if took > statesWithin {
		r.fail("line-within", "the daemon logged %q for %s, k1, no, fail at %s, %s after %s, past the bound of %s",
			statesHeldLine, issue.key, line.at.UTC().Format(time.RFC3339Nano), took.Round(time.Millisecond), statesWrite, statesWithin)
	}
	if got := r.phaseOf(issue, "phase"); got != phase.Testing {
		r.fail("phase", "GET /legion/v1/state shows %s in %s after the daemon held k1's fail, want %s: its tester has not completed", issue.key, got, phase.Testing)
	}
	r.note("read back: GET /legion/v1/state shows %s in %s after the daemon held k1's fail: its tester has not completed", issue.key, phase.Testing)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
}

// passGoesToReview is the case pass-goes-to-review: the implementer and the tester record a pass of
// k1 and of k2, the tester's `legion` tool completes testing with no verdict, and within 10 seconds
// of the completion the issue is in reviewing and the daemon has started its reviewer. The
// implementer is given no task, and Dispatch holds the four results. The implementer is a session
// of the case's own, with no pane and no claim, so the daemon publishes no role of it: the case
// gives it the implementer role in Dispatch first (holdRole), since Dispatch stores the role a
// result's session holds, not the one the call names.
func (r *statesProof) passGoesToReview() {
	issue := r.issues["pass-goes-to-review"][0]
	r.readyTester(issue)
	r.opened(issue)
	implementer := "implementer-" + strings.ToLower(issue.key)
	r.holdRole(issue, "implementer", implementer)
	r.record(issue, implementer, "implementer", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	done := r.testerRun(issue, []statesResult{{"k1", "pass"}, {"k2", "pass"}}, "Every check passes.")
	r.movesWithin(issue, phase.Reviewing, "reviewing", done, statesCompletion)
	r.reviewerStarted(issue, done, statesCompletion)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
}

// noCheck is the case no-check: an issue whose Verification document exists and holds no
// before_merge check (its one check, k3, is after_merge), as Dispatch answers it. Its tester
// completes with no verdict and no result. Within 10 seconds of the completion the issue is in
// reviewing and its reviewer started; the implementer is given no task; Dispatch holds no result of
// the issue; and Dispatch published the head's set with no check, computed from that document.
func (r *statesProof) noCheck() {
	issue := r.issues["no-check"][0]
	document := r.noBeforeMergeCheck(issue)
	done := r.testerRun(issue, nil, "No check to run: the Verification document holds no before_merge check.")
	r.movesWithin(issue, phase.Reviewing, "reviewing", done, statesCompletion)
	r.reviewerStarted(issue, done, statesCompletion)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
	r.emptySet(issue, document)
}

// failSendsBack is the case fail-sends-back: the tester records a pass of k1 and a fail of k2 and
// completes with no verdict; the issue goes back to implementing, the tester's phase-finished
// notice the architect's topic received carries the tested head and k2, the state no and the
// reason fail, as the one check that does not pass, and the implementer's task names k2, no and
// fail, and does not name k1. On a second issue the tester records a pass and a fail of k1 and a
// pass of k2, and the notice carries k1, unknown for pass_and_fail, alone, and the task names k1,
// unknown and pass_and_fail, and does not name k2.
func (r *statesProof) failSendsBack() {
	issues := r.issues["fail-sends-back"]
	r.sentBack(issues[0], []statesResult{{"k1", "pass"}, {"k2", "fail"}}, "implementing", record.FailingCheck{Check: "k2", State: "no", Reason: "fail"})
	r.sentBack(issues[1], []statesResult{{"k1", "pass"}, {"k1", "fail"}, {"k2", "pass"}}, "implementing", record.FailingCheck{Check: "k1", State: "unknown", Reason: "pass_and_fail"})
}

// sentBack makes one run that sends issue back: the tester's results, its completion, the move
// back to implementing within statesWithin of the completion (assertion names it), the tester's one
// phase-finished notice the architect's topic received, whose head is the issue's head and whose
// failing is failing, compared whole, the implementer's pending task, which carries the reason
// that notice gives (the move writes both from one value; neither is compared with a literal),
// names each check of failing with its state and its reason (statesNamesState), and names no other
// check of results (statesNamesCheck), the daemon's line of the move, with move implementing, the
// issue's head and failing the ids of failing, the states the daemon holds at the head, each check
// of failing in its state for its reason, and the results Dispatch holds of issue.
func (r *statesProof) sentBack(issue *statesIssue, results []statesResult, assertion string, failing ...record.FailingCheck) {
	done := r.testerRun(issue, results, "Every check passes.")
	r.movesWithin(issue, phase.Implementing, assertion, done, statesCompletion)
	task := r.implementerTask(issue)
	r.note("read back: the implementer has a pending task in the daemon's store (%d bytes)", len(task))
	var told []record.Notice
	r.until("notice-fields", "the tester's phase-finished notice of "+issue.key+" on its architect's topic", statesWithin, func() bool {
		told = r.testerNotices(issue.key)
		return len(told) > 0
	})
	if len(told) != 1 || told[0].Head != issue.h1() || !slices.Equal(told[0].Failing, failing) || told[0].WaitsFor != "" || len(told[0].Waiting) != 0 {
		r.fail("notice-fields", "the tester's phase-finished notices of %s on its architect's topic = %+v, want one with the head %s and failing %+v", issue.key, told, issue.h1(), failing)
	}
	if told[0].Reason == "" || !strings.Contains(task, told[0].Reason) {
		r.fail("task-carries-notice", "the implementer's task of %s does not carry the reason %q its tester's notice gives: %q", issue.key, told[0].Reason, task)
	}
	var passing []string
	for _, result := range results {
		if !slices.ContainsFunc(failing, func(check record.FailingCheck) bool { return check.Check == result.check }) && !slices.Contains(passing, result.check) {
			passing = append(passing, result.check)
		}
	}
	for _, check := range failing {
		if !statesNamesState(check).MatchString(task) {
			r.fail("task-names", "the implementer's task of %s does not name %s with the state %s and the reason %s: %q", issue.key, check.Check, check.State, check.Reason, task)
		}
	}
	for _, check := range passing {
		if statesNamesCheck(check).MatchString(task) {
			r.fail("task-names", "the implementer's task of %s names %s, whose results pass at %s: %q", issue.key, check, issue.h1(), task)
		}
	}
	r.note("read back: the implementer's task of %s names %+v and none of %v: %q", issue.key, failing, passing, task)
	r.note("the tester's notice carries the head %s and failing %+v, and the implementer's task carries its reason", told[0].Head, told[0].Failing)
	var ids []string
	for _, check := range failing {
		ids = append(ids, check.Check)
	}
	line := r.moveLine(issue, string(phase.Implementing), "move-line")
	if line.Attrs["head"] != issue.h1() || !slices.Equal(attrStrings(line.Attrs["failing"]), ids) || len(attrStrings(line.Attrs["waiting"])) != 0 {
		r.fail("move-line", "the daemon's line %q of %s = %v, want the head %s and failing %v", statesMoveDecided, issue.key, line.Attrs, issue.h1(), ids)
	}
	held := r.heldStates(issue, "held-states")
	for _, check := range failing {
		if state := held.States[check.Check]; state.State != check.State || state.Reason != check.Reason {
			r.fail("held-states", "the daemon holds %s of %s at %s as %+v, want %s for %s", check.Check, issue.key, issue.h1(), state, check.State, check.Reason)
		}
	}
	r.note("read back: the daemon's line of the move names the head %s and failing %v, and it holds each of them at that head as the notice says", issue.h1(), ids)
	r.resultsHeld(issue)
}

// statesNamesCheck matches a text that names check as a word of its own.
func statesNamesCheck(check string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(check) + `\b`)
}

// statesNamesState matches a text that names check's id, then its state, then its reason, each a
// word of its own, in one clause: no full stop or semicolon between them. A title that names the
// check (the issues of fail-sends-back are titled by the checks they fail) ends its sentence
// before the move's reason names a state, so it does not match in the reason's place.
func statesNamesState(check record.FailingCheck) *regexp.Regexp {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(check.Check) + `\b[^.;]*\b` + regexp.QuoteMeta(check.State) + `\b[^.;]*\b` +
		regexp.QuoteMeta(check.Reason) + `\b`)
}

// completionBeforeEvent is the case completion-before-event: with the states from before the
// results held, the run's own nats-server is stopped (SIGSTOP, by the pid the run started it
// with). The tester records a pass of k1 and of k2, writes its test record and completes testing.
// For 10 seconds the issue stays in testing and the daemon starts no worker, and the architect is
// told once, in the tester's phase-finished notice, whose head is the tested head and whose
// waits_for is fence, and the daemon's line of the move says it waits, at that head, for the
// fence: the move waits for Dispatch's check states. Then the broker is continued (SIGCONT),
// Dispatch's outbox and the daemon's consumer deliver what waited, and the issue goes to reviewing
// within 10 seconds of the SIGCONT. Once its reviewer starts, the implementer has been given no
// task, and Dispatch holds the tester's two results.
func (r *statesProof) completionBeforeEvent() {
	issue := r.issues["completion-before-event"][0]
	r.readyTester(issue)
	r.opened(issue)
	r.heldBefore(issue)
	r.stopBroker()
	defer r.continueBroker()
	r.record(issue, issue.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(issue)
	claims := r.issueClaims(issue)
	done := r.complete(issue, "Every check passes.")
	r.staysTesting(issue, done, statesCompletion)
	if now := r.issueClaims(issue); !slices.Equal(now, claims) {
		r.fail("starts-no-worker", "the daemon holds the claims %v of %s while the move waited, and held %v before the completion", now, issue.key, claims)
	}
	notices := r.architectNotices(issue.key, "phase-finished")
	if len(notices) != 1 {
		r.fail("notice", "%s's architect was told %d phase-finished notices while the move waited, want one: %v", issue.key, len(notices), notices)
	}
	told := r.testerNotices(issue.key)
	if len(told) != 1 || told[0].Head != issue.h1() || told[0].WaitsFor != "fence" || len(told[0].Failing) != 0 {
		r.fail("notice", "the tester's phase-finished notices of %s while the move waited = %+v, want one with the head %s and waits_for fence", issue.key, told, issue.h1())
	}
	r.note("read back: the tester's one phase-finished notice carries the head %s and waits_for %s", told[0].Head, told[0].WaitsFor)
	waits := r.moveLine(issue, "waits", "move-line")
	if waits.Attrs["head"] != issue.h1() || waits.Attrs["waits_for"] != "fence" || len(attrStrings(waits.Attrs["failing"])) != 0 {
		r.fail("move-line", "the daemon's line %q of %s = %v, want move waits, the head %s and waits_for fence", statesMoveDecided, issue.key, waits.Attrs, issue.h1())
	}
	r.note("read back: the daemon's line of the move says it waits, at %s, for the fence", issue.h1())
	continued := r.continueBroker()
	if continued.IsZero() {
		r.fail("broker", "the run's nats-server was not continued, so nothing can be measured from the SIGCONT")
	}
	r.movesWithin(issue, phase.Reviewing, "moves-after", continued, statesContinue)
	r.reviewerLaunched(issue, "moves-after", continued, statesContinue)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
}
