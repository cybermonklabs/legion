//go:build e2e

package daemon

import (
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The cases of the testing move whose evidence is a CI job's: each issue's Verification document
// holds k1 and k2, which the tester proves by its own results, and k3, whose ci_check names the CI
// job acme-unit (statesVerificationCI). They extend the rows late-terminal, before-start and
// former-head of the ci-results-from-record group (check_states_live_ci_results_test.go) with a
// real tester's pane: the CI events go to the real listener's /webhook/github
// as signed GitHub deliveries, Dispatch reads each run from the listener's CI record, the daemon
// runs with Config.TestingLeavesCI off, as it wires it, and in each case the stand-in of GitHub
// logs no request attributable to Dispatch's state settlement (settler-requests).
//
//   - ci-terminal-late: k3's run at H1 is in progress in the record. The tester records a pass of k1
//     and of k2 at H1 and completes testing. For 10 seconds the issue stays in testing, the daemon
//     holds k3 at H1 no with the CI case not_completed, and it starts no worker; the tester's notice
//     says the move waits for k3. Then the terminal event of k3's run, concluded with success,
//     reaches the listener, and within 10 seconds of it the issue goes to reviewing.
//   - ci-before-the-start: the record of H1 holds k3's run concluded with success before Dispatch
//     starts (the listener records it and is killed before its summary loop settles it, so no CI
//     event of it reaches the bus); Dispatch starts, and its first state of k3 at H1 is yes, and no
//     CI event of #n reaches the bus through the case's end, the listener staying down. The tester
//     records a pass of k1 and of k2 at H1 and completes, and within 10 seconds the issue goes to
//     reviewing.
//   - ci-former-head-missed: k3's run at H1 is in progress in the record. The tester records a pass
//     of k1 and of k2 at H1 and completes, and the issue stays in testing. Then #n's synchronize to
//     H2 and the terminal success of k3's run at H2 alone reach the listener; the run at H1 never
//     ends. Within 10 seconds of the push the issue goes back to implementing, the implementer's
//     task naming k3, H1 and H2, and k3 at H1 is never published yes.

// openWithRunning opens issue's pull request at H1 with k3's CI job running there: the opened
// delivery, then the job's check run, created in progress, both to the listener, and GitHub holding
// that run. It answers the pull request and the run, once Dispatch has published k3 at H1 with the
// CI case not_completed.
func (r *statesProof) openWithRunning(issue *statesIssue, from time.Time) (statesPull, statesRun) {
	r.t.Helper()
	h1 := issue.h1()
	running := nextRun("in_progress", "", time.Now())
	r.github.holds(h1, running)
	pull := r.open(issue, h1, time.Now())
	issue.opened = true
	r.listener.post("check_run", checkRunHook("created", pull, h1, running))
	r.note("posted the opened delivery of #%d at H1 %.12s and %s's check run %d there, in progress, to the listener", pull.number, h1, statesCIJob, running.id)
	progress := r.awaitState(issue, h1, from, "the in-progress delivery", "k3-not-completed", func(event statesEvent) bool {
		return event.ciCase == "not_completed"
	})
	r.note("read back: %s", progress)
	return pull, running
}

// ciTerminalLate is the case ci-terminal-late (the file's comment).
func (r *statesProof) ciTerminalLate() {
	issue := r.issues["ci-terminal-late"][0]
	from := time.Now()
	r.readyTester(issue)
	h1 := issue.h1()
	pull, running := r.openWithRunning(issue, from)
	r.record(issue, issue.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(issue)
	done := r.complete(issue, "Every check passes.")
	r.staysTesting(issue, done, statesCompletion)
	if held, ok := r.daemonHolds(issue.key, liveRepo, h1, "k3"); !ok || held.State != "no" || held.CICase != "not_completed" {
		r.fail("k3-not-completed", "the daemon holds k3 at H1 %.12s of %s as %+v (held %t), want no with the CI case not_completed", h1, issue.key, held, ok)
	}
	told := r.testerNotices(issue.key)
	if len(told) != 1 || told[0].Head != h1 || told[0].WaitsFor != "checks" || strings.Join(told[0].Waiting, ",") != "k3" || len(told[0].Failing) != 0 {
		r.fail("notice", "the tester's phase-finished notices of %s while the move waited = %+v, want one with the head %s waiting for k3", issue.key, told, h1)
	}
	r.note("read back: the daemon holds k3 at H1 no (not_completed), and the tester's one notice says the move waits at %.12s for %v", h1, told[0].Waiting)

	ended := running
	ended.status, ended.conclusion, ended.completedAt = "completed", "success", time.Now()
	r.github.holds(h1, ended)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", pull, h1, ended))
	r.note("posted the terminal success of check run %d at H1 %.12s to the listener", ended.id, h1)
	r.movesWithin(issue, phase.Reviewing, "to-reviewing", terminal, "the terminal event")
	r.noSettlerRequests(from)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
}

// ciBeforeTheStart is the case ci-before-the-start (the file's comment).
func (r *statesProof) ciBeforeTheStart() {
	issue := r.issues["ci-before-the-start"][0]
	from := time.Now()
	r.readyTester(issue)
	h1 := issue.h1()
	pull := r.open(issue, h1, time.Now())
	issue.opened = true
	first := r.awaitState(issue, h1, from, "the opened delivery", "head-state", func(statesEvent) bool { return true })
	r.note("opened #%d at H1 %.12s: k3 there is %s", pull.number, h1, first)

	r.dispatch.stop()
	r.note("stopped Dispatch (SIGINT)")
	defer r.listener.start()
	run := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(h1, run)
	r.listener.post("check_run", checkRunHook("completed", pull, h1, run))
	written := time.Now()
	r.listener.kill()
	r.note("posted %s's terminal success at H1 %.12s (check run %d) to the listener, which answered 200 once it recorded it, then killed the listener", statesCIJob, h1, run.id)
	if held, err := recordHeld(r.ciRecords, pull.number, h1); err != nil || !held {
		r.fail("record-held", "the CI record's bucket holds no record of #%d at %.12s after the listener answered its delivery (%v)", pull.number, h1, err)
	}
	restarted := time.Now()
	r.dispatchStarted = restarted
	r.dispatch.start()
	r.note("started Dispatch again on its database and its broker, with the listener still down")
	yes := r.awaitState(issue, h1, restarted, "Dispatch's start", "initial-event", func(statesEvent) bool { return true })
	if !isYes(yes) || yes.ciCase != "success" {
		r.fail("initial-event", "the first state of k3 at H1 %.12s of %s after Dispatch's start is %s, want yes with the CI case success from the record it holds", h1, issue.key, yes)
	}
	r.note("read back: %s after Dispatch's start, %s", yes, yes.at.Sub(restarted).Round(time.Millisecond))
	// The Dispatch started again has a CI reconcile pass of its own, with a token of its own: no
	// later case hands a head to that pass before the stand-in knows it.
	r.github.awaitReconcileToken(restarted, statesWait)

	r.record(issue, issue.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(issue)
	done := r.complete(issue, "Every check passes.")
	r.movesWithin(issue, phase.Reviewing, "to-reviewing", done, statesCompletion)
	if settled := r.bus.settlementsOf(pull.number, written); len(settled) > 0 {
		r.fail("no-ci-event", "the bus carried %d settlements of #%d after the record's write, so a CI event came after Dispatch's start", len(settled), pull.number)
	}
	r.note("read back: no CI event of #%d reached the bus after the record's write", pull.number)
	r.noSettlerRequests(from)
	r.noImplementerTask(issue)
	r.resultsHeld(issue)
}

// ciFormerHeadMissed is the case ci-former-head-missed (the file's comment).
func (r *statesProof) ciFormerHeadMissed() {
	issue := r.issues["ci-former-head-missed"][0]
	from := time.Now()
	r.readyTester(issue)
	h1, h2 := issue.h1(), issue.head("H2")
	r.openWithRunning(issue, from)
	r.record(issue, issue.session, "tester", statesResult{"k1", "pass"}, statesResult{"k2", "pass"})
	r.writeTestRecord(issue)
	done := r.complete(issue, "Every check passes.")
	r.until("waits", "the tester's phase-finished notice of "+issue.key+" on its architect's topic", statesWithin, func() bool {
		return len(r.testerNotices(issue.key)) > 0
	})
	if got := r.phaseOf(issue, "stays-testing"); got != phase.Testing {
		r.fail("stays-testing", "GET /legion/v1/state shows %s in %s %s after %s, while k3's run at H1 goes on", issue.key, got, time.Since(done).Round(time.Millisecond), statesCompletion)
	}
	r.note("read back: %s stays in %s, its tester's notice waiting for %v at %.12s", issue.key, phase.Testing, r.testerNotices(issue.key)[0].Waiting, h1)

	success := nextRun("completed", "success", time.Now().Add(-time.Minute))
	r.github.holds(h2, success)
	atH2 := issue.pullAt(h2, time.Now())
	r.github.pull(atH2)
	pushed := time.Now()
	r.listener.post("pull_request", pullRequestHook("synchronize", atH2, h1))
	r.listener.post("check_run", checkRunHook("completed", atH2, h2, success))
	r.note("posted #%d's synchronize from H1 %.12s to H2 %.12s, then %s's terminal success at H2 alone (check run %d); the run at H1 never ends",
		atH2.number, h1, h2, statesCIJob, success.id)
	r.movesWithin(issue, phase.Implementing, "back-to-implementing", pushed, "the push to H2")
	task := r.implementerTask(issue)
	for _, named := range []string{"k3", h1, h2} {
		if !strings.Contains(task, named) {
			r.fail("task-names", "the implementer's task of %s does not name %s: %q", issue.key, named, task)
		}
	}
	r.note("read back: the implementer's task of %s names k3, H1 and H2: %q", issue.key, task)
	if atH1 := r.bus.statesOf(issue.key, "k3", h1, from); isYesAny(atH1) {
		r.fail("no-yes-at-h1", "k3 at the former head H1 %.12s was published yes: %s", h1, eventLines(atH1))
	}
	if state, reason, ciCase, held := r.publishedState(issue.key, "k3", h1); !held || state == "yes" {
		r.fail("no-yes-at-h1", "Dispatch's check_states holds k3 at H1 %.12s as %q (%s/%s, held %t), want not yes", h1, state, reason, ciCase, held)
	}
	r.note("read back: k3 at H1 never published yes (%s)", eventLines(r.bus.statesOf(issue.key, "k3", h1, from)))
	r.noSettlerRequests(from)
}
