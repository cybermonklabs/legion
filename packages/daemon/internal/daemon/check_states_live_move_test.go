//go:build e2e

package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The cases of the testing move:
// the tester records its results with the real `dispatch result`, writes its test record with the
// real `dispatch handoff-write`, and its real `legion` tool completes testing with its verdict.
// This release's Dispatch stores each check's state and appends no check.state_changed event, and
// it stores no check states serial with a test record, so the daemon, which holds no state, moves
// the issue by the tester's verdict: on to reviewing for a pass, back to implementing for a fail.
// Each case runs on issues of its own and prints `== <case>`, what it drove and read, and
// `ok <case> (<n>s)` or `FAIL <case> at <assertion>: ...`. Each bound of 10 seconds is measured
// from the operation that triggers the answer, never from the read, and an answer that comes later
// than the bound fails at `<assertion>-within`. Every test record a case writes carries no serial
// (no-serial), and every move holds that Dispatch stored the issue's states naming no event, that
// the broker carried no check.state_changed of the issue, and that the daemon holds no state of it
// (storedNotSent: states-stored, no-state-event, daemon-holds-none).
//
//   - one-record: the tester records a pass of k1 and a fail of k2 and completes with the summary
//     "Every check passes." and the verdict fail; the issue goes back to implementing, whatever the
//     summary says. A second run, on an issue of its own, records passes of both and completes with
//     the verdict pass: it goes to reviewing and gives the implementer no task.
//   - daemon-records-nothing: the two runs of one-record; then no request in the log of the
//     daemon's proxy to Dispatch is a write to a route that records or retracts a result, whatever
//     token or session it names, and every such request of Dispatch's access log, and every row of
//     check_results, spec_check_results (this tree's table of CI results, which the check's text
//     names ci_check_results) and check_result_retractions (the one retraction table this tree
//     has), names a tester's or an implementer's session of the run, and never the daemon's.
//   - dispatch-tells: the tester records a fail of k1, which Dispatch stores at the head as no for
//     fail; for 10 seconds from the write the broker carries no check.state_changed of the issue,
//     the daemon's log holds no `workflow: a check state is held` line of it, the issue stays in
//     testing and the daemon starts no worker of it. The tester then completes with the verdict
//     pass, and the issue goes to reviewing within 10 seconds: the verdict decides, whatever state
//     Dispatch stores.
//   - pass-goes-to-review: the implementer's and the tester's passes of k1 and k2 and the verdict
//     pass; within 10 seconds of the completion the issue is in reviewing and the daemon has
//     started the reviewer.
//   - no-check: an issue whose Verification document holds no before_merge check goes to reviewing
//     within 10 seconds of its tester's completion with the verdict pass, and Dispatch holds no
//     result of it and stores its head's set with no check.
//   - fail-sends-back: a pass of k1, a fail of k2 and the verdict fail send the issue back; the
//     tester's notice carries its summary and none of the fields a state names, and the
//     implementer's task names the test record at the version the daemon took and the head it
//     tested, and gives no reason, since no state names one.
//   - serial-less-completion: a group of five rows, check_states_live_serial_test.go.

// statesMoveCaseOrder is every case of the testing move, in the order a run makes them, after the
// ci-results-from-record group (statesCaseOrder). The group serial-less-completion stops the
// daemon in its last row, so it comes last.
var statesMoveCaseOrder = []statesCase{
	{name: "one-record", issues: []statesIssueSpec{
		{row: "one-record", title: "One record and the tester's fail send the issue back", document: statesVerification, tester: statesPaneTester},
		{row: "one-record", title: "One record and the tester's pass send the issue to review", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("one-record", r.oneRecord) }},
	{name: "daemon-records-nothing", issues: []statesIssueSpec{
		{row: "daemon-records-nothing", title: "The daemon records nothing: a round that fails k2", document: statesVerification, tester: statesPaneTester},
		{row: "daemon-records-nothing", title: "The daemon records nothing: a round that passes both checks", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("daemon-records-nothing", r.daemonRecordsNothing) }},
	{name: "dispatch-tells", issues: []statesIssueSpec{
		{row: "dispatch-tells", title: "Dispatch tells the daemon nothing of a fail of k1", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("dispatch-tells", r.dispatchTells) }},
	{name: "pass-goes-to-review", issues: []statesIssueSpec{
		{row: "pass-goes-to-review", title: "Every check passes, recorded by the implementer and the tester", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("pass-goes-to-review", r.passGoesToReview) }},
	{name: "no-check", issues: []statesIssueSpec{
		{row: "no-check", title: "No before_merge check in the Verification document", document: statesNoBeforeMerge, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("no-check", r.noCheck) }},
	{name: "fail-sends-back", issues: []statesIssueSpec{
		{row: "fail-sends-back", title: "The tester's fail sends the issue back to its implementer", document: statesVerification, tester: statesPaneTester},
	}, run: func(r *statesProof) { r.row("fail-sends-back", r.failSendsBack) }},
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

// statesSummary is the summary every completion of the testing move sends, whatever its verdict.
const statesSummary = "Every check passes."

// oneRecord is the case one-record: the tester records a pass of k1 and a fail of k2, and its
// `legion` tool completes testing with the summary "Every check passes." and the verdict fail; the
// issue goes back to implementing, the implementer has a task, and the tester's phase-finished
// notice carries the summary and none of the fields a state names (sentBack). In a second run, on
// an issue of its own, the tester records a pass of both checks and completes with the verdict
// pass; the issue goes to reviewing, its reviewer starts, and the implementer is given no task:
// the verdict decides, whatever the completion's summary says. Each run reads back the results
// Dispatch holds of its issue.
func (r *statesProof) oneRecord() {
	issues := r.issues["one-record"]
	r.oneRecordRuns(issues[0], issues[1])
}

// oneRecordRuns makes the two runs of the case one-record, on failing and passing.
func (r *statesProof) oneRecordRuns(failing, passing *statesIssue) {
	r.sentBack(failing, []statesResult{{"k1", "pass"}, {"k2", "fail"}}, "back-to-implementing")
	done := r.testerRun(passing, []statesResult{{"k1", "pass"}, {"k2", "pass"}}, statesSummary, "pass")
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
// `dispatch` command, and Dispatch stores k1 at the head as no for fail (states-stored). For 10
// seconds from the start of that write the issue stays in testing and the daemon starts no worker
// of it (stays-testing, starts-no-worker); then the broker has carried no check.state_changed of
// the issue (no-state-event), the daemon's log holds no `workflow: a check state is held` line of
// it (daemon-holds-none), and the implementer has been given no task (no-task). The tester then
// writes its test record and completes with the verdict pass, and within 10 seconds of the
// completion the issue is in reviewing (reviewing, reviewing-within), with k1 still stored no:
// the verdict decides, whatever state Dispatch stores. The case reads back the results Dispatch
// holds of the issue.
func (r *statesProof) dispatchTells() {
	issue := r.issues["dispatch-tells"][0]
	r.readyTester(issue)
	r.opened(issue)
	sent := time.Now()
	r.record(issue, issue.session, "tester", statesResult{"k1", "fail"})
	stored := r.awaitStored(issue, "k1", issue.h1(), statesWrite, "states-stored", func(state statesStoredState) bool {
		return state.state == "no" && state.reason == "fail"
	})
	r.note("read back: Dispatch stores k1 at %s of %s %s, read %s after %s", issue.h1(), issue.key, stored, stored.at.Sub(sent).Round(time.Millisecond), statesWrite)
	r.staysTesting(issue, sent, statesWrite)
	if events := r.bus.stateEventsOf(issue.key); len(events) > 0 {
		r.fail("no-state-event", "the broker carried check.state_changed events of %s within %s of %s: %s", issue.key, statesWithin, statesWrite, eventLines(events))
	}
	if lines := r.heldLines(issue.key); len(lines) > 0 {
		r.fail("daemon-holds-none", "the daemon's log holds %d %q lines of %s within %s of %s, want none", len(lines), statesHeldLine, issue.key, statesWithin, statesWrite)
	}
	r.note("read back: for %s after %s the broker carried no check.state_changed of %s and the daemon's log holds no %q line of it", statesWithin, statesWrite, issue.key, statesHeldLine)
	r.noImplementerTask(issue)
	r.writeTestRecord(issue)
	done := r.complete(issue, statesSummary, "pass")
	r.movesWithin(issue, phase.Reviewing, "reviewing", done, statesCompletion)
	r.resultsHeld(issue)
}

// passGoesToReview is the case pass-goes-to-review: the implementer and the tester record a pass of
// k1 and of k2, the tester's `legion` tool completes testing with the verdict pass, and within 10
// seconds of the completion the issue is in reviewing and the daemon has started its reviewer. The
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
	done := r.testerRun(issue, []statesResult{{"k1", "pass"}, {"k2", "pass"}}, statesSummary, "pass")
	r.movesWithin(issue, phase.Reviewing, "reviewing", done, statesCompletion)
	r.reviewerStarted(issue, done, statesCompletion)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
}

// noCheck is the case no-check: an issue whose Verification document exists and holds no
// before_merge check (its one check, k3, is after_merge), as Dispatch answers it. Its tester
// completes with the verdict pass and no result. Within 10 seconds of the completion the issue is
// in reviewing and its reviewer started; the implementer is given no task; Dispatch holds no result
// of the issue; and Dispatch stores the head's set with no check, computed from that document.
func (r *statesProof) noCheck() {
	issue := r.issues["no-check"][0]
	document := r.noBeforeMergeCheck(issue)
	done := r.testerRun(issue, nil, "No check to run: the Verification document holds no before_merge check.", "pass")
	r.movesWithin(issue, phase.Reviewing, "reviewing", done, statesCompletion)
	r.reviewerStarted(issue, done, statesCompletion)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
	r.emptySet(issue, document)
}

// failSendsBack is the case fail-sends-back: the tester records a pass of k1 and a fail of k2 and
// completes with the verdict fail, and the issue goes back to implementing (sentBack).
func (r *statesProof) failSendsBack() {
	issue := r.issues["fail-sends-back"][0]
	r.sentBack(issue, []statesResult{{"k1", "pass"}, {"k2", "fail"}}, "implementing")
}

// sentBack makes one run that sends issue back on its tester's verdict: the tester's results, its
// test record, its completion with the summary "Every check passes." and the verdict fail, and the
// move back to implementing within statesWithin of the completion (assertion names it). The
// tester's one phase-finished notice the architect's topic received carries that summary and none
// of the fields a state names, no head, failing, waits_for, waiting or reason (notice-fields). The
// implementer's pending task names the tester's test record at the version the daemon took, with
// the command that reads it, and the head the record names, and it gives no reason, since no state
// names one (task-names). The case reads back the results Dispatch holds of issue.
func (r *statesProof) sentBack(issue *statesIssue, results []statesResult, assertion string) {
	done := r.testerRun(issue, results, statesSummary, "fail")
	r.movesWithin(issue, phase.Implementing, assertion, done, statesCompletion)
	task := r.implementerTask(issue)
	r.note("read back: the implementer has a pending task in the daemon's store (%d bytes)", len(task))
	var told []record.Notice
	r.until("notice-fields", "the tester's phase-finished notice of "+issue.key+" on its architect's topic", statesWithin, func() bool {
		told = r.testerNotices(issue.key)
		return len(told) > 0
	})
	if len(told) != 1 || told[0].Summary != statesSummary || told[0].Head != "" || len(told[0].Failing) != 0 || told[0].WaitsFor != "" ||
		len(told[0].Waiting) != 0 || told[0].Reason != "" {
		r.fail("notice-fields", "the tester's phase-finished notices of %s on its architect's topic = %+v, want one with the summary %q and no head, failing, waits_for, waiting or reason",
			issue.key, told, statesSummary)
	}
	r.note("read back: the tester's one notice carries the summary %q and none of the fields a state names", told[0].Summary)
	latest := r.dispatch.latest(issue.key, "test")
	named := []string{
		fmt.Sprintf("Handoff: test version %d (dispatch handoff-read --issue %s --phase test --version %d)", latest.Version, issue.key, latest.Version),
		"Handoff commit: " + issue.h1() + ".",
	}
	for _, words := range named {
		if !strings.Contains(task, words) {
			r.fail("task-names", "the implementer's task of %s does not say %q: %q", issue.key, words, task)
		}
	}
	if strings.Contains(task, " Reason: ") {
		r.fail("task-names", "the implementer's task of %s gives a reason, which no state names on a fail the verdict decides: %q", issue.key, task)
	}
	r.note("read back: the implementer's task of %s names the test record %s at version %d and the head %s, and gives no reason: %q",
		issue.key, latest.ID, latest.Version, issue.h1(), task)
	r.resultsHeld(issue)
}
