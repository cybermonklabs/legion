//go:build e2e

package daemon

import (
	"fmt"
	"slices"
	"strconv"
	"time"
)

// The case group ci-counted-events: a CI check counts a pull request's own runs, never a run by
// hand at the same commit. A check run of GitHub Actions counts only where its suite's workflow run
// was started by one of the six counted events (push, pull_request, pull_request_review,
// pull_request_target, deployment, deployment_status) or by an event the producer could not learn;
// a run of another App counts under the App the repository's `.dispatch/ci-checks.yaml` names for
// its name. Each suite's event reaches the CI record from a signed workflow_run delivery to the
// listener, or from the CI reconcile pass's listing of the head's workflow runs; each state is read
// as Dispatch published it on the broker, as Dispatch's check_states holds it, and as the daemon
// took it, the run it stands on by its result id (ci-run:<check run>), and each run's App, suite
// and event from the CI record itself. In every row the stand-in's log holds no request
// attributable to state settlement (settler-requests). k3's run is acme-unit, of GitHub Actions,
// unless a row says otherwise.
//
//   - manual-newer: a counted failure (pull_request), then a higher-id success of a
//     workflow_dispatch suite, its event delivered first: k3 is published no on the failure
//     (counted-failure), and stays no (stays-no); the record holds the failure as the check's run
//     with its suite, and both events, and not the dispatched run (record).
//   - manual-failure: for each of the six counted events, a success of a suite that event started,
//     then a higher-id failure of a workflow_dispatch suite: each is published yes on its success
//     (counted-yes) and stays yes (stays-yes), the record holding each event; and a success of the
//     external App the file names for acme-deploy, whose suite no workflow_run names, then a
//     higher-id GitHub Actions failure of acme-deploy in a workflow_dispatch suite: yes on the
//     external run and stays yes, the record holding the run with that App and no event for its
//     suite (record).
//   - lower-id-counted-late: the higher-id dispatched success is delivered first, then the
//     lower-id counted failure. With every suite unclassified until both runs are in, then the
//     dispatched suite classified, then the counted one, and in a second pull request with the
//     dispatched suite classified before its run: each ends no on the counted failure
//     (lower-id-result), and the record holds the failure and not the dispatched run (record).
//   - rerun-same-suite: a failure of a counted suite, then a higher-id success in that suite: no on
//     the first (first-run), then yes on the rerun (rerun-replaces), the record holding the rerun
//     as the suite's one run (record).
//   - rerun-counted-suite: a failure of a counted suite, then a higher-id success of another
//     counted suite (push): no, then yes on the second (other-suite-replaces), the record holding
//     the second as the check's run and the first as its suite's candidate (record).
//   - late-classification: a failure and a higher-id success, each of a suite no event names yet:
//     yes on the success (basis); then the failure's suite is classified pull_request and the
//     success's workflow_dispatch: the yes is revoked, and k3 is published no on the failure
//     (revoked), the record holding the failure and not the dispatched run (record).
//   - unknown-event: GitHub holds a failure and a higher-id success at the head, and its listing of
//     the head's workflow runs names the failure's suite (pull_request) and not the success's; no
//     webhook of either reaches the listener. The CI reconcile pass reads the head's runs
//     (recovery-read) and its workflow runs (events-read), k3 is published yes on the success,
//     whose suite counts as an unknown event (unknown-counts), and Dispatch's log names that suite
//     (suite-log). Then a workflow_run delivery classifies it workflow_dispatch: k3 is published no
//     on the failure (classified).
//   - uncounted-running: a counted success publishes yes (counted-yes), and the listener settles
//     the pull request; then a workflow_dispatch suite's workflow_run in progress and its higher-id
//     check run in progress: for statesHold after, no state of k3 and no settlement of the pull
//     request reaches the bus, Dispatch and the daemon hold yes (no-change), and the record's
//     generation, settled snapshot, last event's time, runs, suites and statuses are those before,
//     while it holds the suite's event (record-unchanged). Then, with the listener started again
//     with verify on, a second pull request's counted run is in progress when a workflow_dispatch
//     suite starts running there, which moves none of those record fields
//     (verified-uncounted-unchanged); the counted run completes while the uncounted suite still
//     runs, and GitHub's check suites of the head say so (each with its App's slug, its run count
//     and its last change): Dispatch's verify loop reads the head's suites, the listener settles at
//     the record's generation and settled snapshot, which a verified revision stands behind, the
//     settlement names the counted run alone and nothing running, and k3 is published yes on it,
//     held by Dispatch and the daemon (verify-answer). Another run of the uncounted suite then
//     moves no settled record field, and no settlement or state follows
//     (verified-uncounted-unchanged).
//   - old-record-repaired: the record of the head as the release before wrote it holds the
//     higher-id workflow_dispatch success as acme-unit's run, with no suite and no webhook mark;
//     GitHub holds it and the lower-id counted failure, and lists both suites' events. k3 is
//     published yes from that record before the CI reconcile pass reads the head (legacy-yes);
//     the pass reads it (recovery-read), and k3 is published no on the failure (repaired), the
//     record holding the failure with its suite and not the dispatched run (record).

// statesCIEventsGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesCIEventsGroup = "ci-counted-events"

// statesCIEventsRows is the group's rows, in the order a run makes them.
var statesCIEventsRows = []string{
	"manual-newer", "manual-failure", "lower-id-counted-late", "rerun-same-suite", "rerun-counted-suite",
	"late-classification", "unknown-event", "uncounted-running", "old-record-repaired",
}

// statesCountedEvents is every workflow event a counted suite can be started by.
var statesCountedEvents = []string{"push", "pull_request", "pull_request_review", "pull_request_target", "deployment", "deployment_status"}

// statesCIEventsIssues is each issue of the group, by its row: manual-failure's are one for each
// counted event, in statesCountedEvents' order, then the external App's.
var statesCIEventsIssues = func() []statesIssueSpec {
	specs := []statesIssueSpec{{row: "manual-newer", title: "A later run by hand never replaces a counted failure"}}
	for _, event := range statesCountedEvents {
		specs = append(specs, statesIssueSpec{row: "manual-failure", title: "A " + event + " success stands over a later failure by hand"})
	}
	specs = append(specs,
		statesIssueSpec{row: "manual-failure", title: "An external App's success stands over a later failure by hand", verification: statesCIDocument(statesExternalJob)},
		statesIssueSpec{row: "lower-id-counted-late", title: "A lower counted run after an unclassified run by hand decides"},
		statesIssueSpec{row: "lower-id-counted-late", title: "A lower counted run after a classified run by hand decides"},
		statesIssueSpec{row: "rerun-same-suite", title: "A rerun in the counted suite replaces its run"},
		statesIssueSpec{row: "rerun-counted-suite", title: "A run of another counted suite replaces the counted run"},
		statesIssueSpec{row: "late-classification", title: "A suite classified by hand late revokes the yes it gave"},
		statesIssueSpec{row: "unknown-event", title: "A suite whose event cannot be learned counts until it is classified"},
		statesIssueSpec{row: "uncounted-running", title: "A running suite by hand changes nothing of the head"},
		statesIssueSpec{row: "uncounted-running", title: "A running suite by hand holds no verify answer"},
		statesIssueSpec{row: "old-record-repaired", title: "An old record holding a run by hand is repaired"},
	)
	return specs
}()

// ciCountedEvents makes the group (group).
func (r *statesProof) ciCountedEvents() {
	r.group(statesCIEventsGroup, statesCIEventsRows, map[string]func(){
		"manual-newer":          r.manualNewer,
		"manual-failure":        r.manualFailure,
		"lower-id-counted-late": r.lowerIDCountedLate,
		"rerun-same-suite":      r.rerunSameSuite,
		"rerun-counted-suite":   r.rerunCountedSuite,
		"late-classification":   r.lateClassification,
		"unknown-event":         r.unknownEvent,
		"uncounted-running":     r.uncountedRunning,
		"old-record-repaired":   r.oldRecordRepaired,
	})
}

// openFresh opens issue's pull request at its head "opened", GitHub's clock of it now, so the CI
// reconcile pass does not take the head up within the row, and answers the pull request, the head
// and k3's first state there.
func (r *statesProof) openFresh(issue *statesIssue) (statesPull, string, statesEvent) {
	from := time.Now()
	head := issue.head("opened")
	pull := r.open(issue, head, time.Now())
	first := r.awaitCheck(issue, "k3", head, from, "the opened delivery", "head-state", anyState)
	r.note("opened #%d of %s at %.12s: k3 there is %s", pull.number, issue.key, head, first)
	return pull, head, first
}

// isCIFailure judges a state that stands on run's failure.
func isCIFailure(run statesRun) func(statesEvent) bool {
	return func(event statesEvent) bool {
		return event.state == "no" && event.ciCase == "failure" && fromRun(event, run)
	}
}

// isCIYes judges a yes that stands on run.
func isCIYes(run statesRun) func(statesEvent) bool {
	return func(event statesEvent) bool { return isYes(event) && fromRun(event, run) }
}

func suiteOf(run statesRun) string { return strconv.FormatInt(run.suiteID(), 10) }

// checkRunIs is "" where the record's run of name is run, in its suite, of its App; else what is
// wrong.
func checkRunIs(record statesRecord, name string, run statesRun) string {
	held, ok := record.Checks[name]
	switch {
	case !ok:
		return fmt.Sprintf("it holds no run of %s", name)
	case held.CheckRunID != uint64(run.id):
		return fmt.Sprintf("its run of %s is %d, want %d", name, held.CheckRunID, run.id)
	case held.SuiteID != suiteOf(run):
		return fmt.Sprintf("its run of %s names the suite %q, want %s", name, held.SuiteID, suiteOf(run))
	case held.AppID != strconv.FormatInt(run.appID(), 10):
		return fmt.Sprintf("its run of %s names the App %q, want %d", name, held.AppID, run.appID())
	}
	return ""
}

// eventIs is "" where the record holds event as the workflow event of run's suite; else what is
// wrong.
func eventIs(record statesRecord, run statesRun, event string) string {
	if held := record.SuiteEvents[suiteOf(run)]; held != event {
		return fmt.Sprintf("it holds %q as the event of suite %s, want %s", held, suiteOf(run), event)
	}
	return ""
}

// lacksRun is "" where the record holds run among no candidate of its name; else what is wrong.
func lacksRun(record statesRecord, run statesRun) string {
	if record.holdsRun(run.name, run.id) {
		return fmt.Sprintf("it holds run %d of %s, of an uncounted suite, among the candidates of %s", run.id, suiteOf(run), run.name)
	}
	return ""
}

func firstWrong(wrongs ...string) string {
	for _, wrong := range wrongs {
		if wrong != "" {
			return wrong
		}
	}
	return ""
}

// manualNewer is the row manual-newer (the group's comment).
func (r *statesProof) manualNewer() {
	issue := r.issues["manual-newer"][0]
	from := time.Now()
	pull, head, _ := r.openFresh(issue)
	counted, manual := nextID(), nextID()
	failure := ciRun(statesCIJob, "completed", "failure", counted)
	success := ciRun(statesCIJob, "completed", "success", manual)
	countedRun, manualRun := workflowRun(counted, "pull_request", failure), workflowRun(manual, "workflow_dispatch", success)
	r.github.holds(head, failure, success)
	r.github.holdsWorkflowRuns(head, countedRun, manualRun)

	r.sendWorkflowRun(pull, head, countedRun)
	r.sendRun(pull, head, failure)
	r.note("posted suite %d's workflow_run (pull_request) and acme-unit's failure there (check run %d)", counted, failure.id)
	no := r.awaitCheck(issue, "k3", head, from, "the counted failure", "counted-failure", isCIFailure(failure))
	r.note("read back: %s", no)

	manualAt := time.Now()
	r.sendWorkflowRun(pull, head, manualRun)
	r.sendRun(pull, head, success)
	r.note("posted suite %d's workflow_run (workflow_dispatch) and acme-unit's success there (check run %d, higher than %d)", manual, success.id, failure.id)
	time.Sleep(statesHold)
	r.stayed(issue, "k3", head, manualAt, "stays-no", "no")
	r.heldAs(issue, no, "stays-no")
	r.recordHolds(pull.number, head, "record", func(record statesRecord) string {
		return firstWrong(checkRunIs(record, statesCIJob, failure), eventIs(record, failure, "pull_request"),
			eventIs(record, success, "workflow_dispatch"), lacksRun(record, success))
	})
	r.note("read back: the record holds check run %d of suite %d (pull_request) as acme-unit's run, and suite %d's event workflow_dispatch, and not run %d", failure.id, counted, manual, success.id)
	r.noSettlerRequests(from)
}

// manualFailure is the row manual-failure (the group's comment).
func (r *statesProof) manualFailure() {
	issues := r.issues["manual-failure"]
	from := time.Now()
	type variant struct {
		issue           *statesIssue
		name, event     string
		pull            statesPull
		head            string
		success, failed statesRun
		yes             statesEvent
	}
	variants := make([]*variant, len(issues))
	for i, issue := range issues {
		v := &variant{issue: issue, name: statesCIJob}
		if i < len(statesCountedEvents) {
			v.event = statesCountedEvents[i]
		} else {
			v.name = statesExternalJob
		}
		v.pull, v.head, _ = r.openFresh(issue)
		suite := nextID()
		v.success = ciRun(v.name, "completed", "success", suite)
		var held []statesWorkflowRun
		if v.event == "" {
			v.success.app = statesExternalApp
		} else {
			counted := workflowRun(suite, v.event, v.success)
			held = append(held, counted)
			r.sendWorkflowRun(v.pull, v.head, counted)
		}
		r.github.holds(v.head, v.success)
		r.github.holdsWorkflowRuns(v.head, held...)
		r.sendRun(v.pull, v.head, v.success)
		variants[i] = v
	}
	for _, v := range variants {
		v.yes = r.awaitCheck(v.issue, "k3", v.head, from, "the counted success", "counted-yes", isCIYes(v.success))
		r.note("read back: %s of #%d (%s of App %d): %s", v.name, v.pull.number, eventOrApp(v.event), v.success.appID(), v.yes)
	}
	failedAt := time.Now()
	for _, v := range variants {
		manual := nextID()
		v.failed = ciRun(v.name, "completed", "failure", manual)
		manualRun := workflowRun(manual, "workflow_dispatch", v.failed)
		r.github.holds(v.head, v.success, v.failed)
		r.sendWorkflowRun(v.pull, v.head, manualRun)
		r.sendRun(v.pull, v.head, v.failed)
	}
	r.note("posted, at each head, a workflow_dispatch suite's workflow_run and a higher-id failure of the head's check in it")
	time.Sleep(statesHold)
	for _, v := range variants {
		r.stayed(v.issue, "k3", v.head, failedAt, "stays-yes", "yes")
		r.heldAs(v.issue, v.yes, "stays-yes")
		r.recordHolds(v.pull.number, v.head, "record", func(record statesRecord) string {
			if v.event == "" {
				if event, known := record.SuiteEvents[suiteOf(v.success)]; known {
					return fmt.Sprintf("it holds the event %q for the external App's suite %s, which no workflow run names", event, suiteOf(v.success))
				}
				return firstWrong(checkRunIs(record, v.name, v.success), eventIs(record, v.failed, "workflow_dispatch"), lacksRun(record, v.failed))
			}
			return firstWrong(checkRunIs(record, v.name, v.success), eventIs(record, v.success, v.event),
				eventIs(record, v.failed, "workflow_dispatch"), lacksRun(record, v.failed))
		})
		r.note("read back: the record of #%d holds check run %d (%s, App %d) as %s's run", v.pull.number, v.success.id, eventOrApp(v.event), v.success.appID(), v.name)
	}
	r.noSettlerRequests(from)
}

// eventOrApp names a variant of manual-failure: its counted event, or the external App's.
func eventOrApp(event string) string {
	if event == "" {
		return "the external App, no workflow event"
	}
	return "event " + event
}

// lowerIDCountedLate is the row lower-id-counted-late (the group's comment).
func (r *statesProof) lowerIDCountedLate() {
	issues := r.issues["lower-id-counted-late"]
	from := time.Now()
	type order struct {
		issue            *statesIssue
		pull             statesPull
		head             string
		failure, success statesRun
	}
	orders := make([]order, len(issues))
	for i, issue := range issues {
		o := order{issue: issue}
		o.pull, o.head, _ = r.openFresh(issue)
		counted := nextID()
		o.failure = ciRun(statesCIJob, "completed", "failure", counted)
		manual := nextID()
		o.success = ciRun(statesCIJob, "completed", "success", manual)
		countedRun, manualRun := workflowRun(counted, "pull_request", o.failure), workflowRun(manual, "workflow_dispatch", o.success)
		r.github.holds(o.head, o.failure, o.success)
		r.github.holdsWorkflowRuns(o.head, countedRun, manualRun)
		if i == 0 {
			r.sendRun(o.pull, o.head, o.success)
			r.sendRun(o.pull, o.head, o.failure)
			r.sendWorkflowRun(o.pull, o.head, manualRun)
			r.sendWorkflowRun(o.pull, o.head, countedRun)
			r.note("#%d: posted the dispatched success (check run %d), the counted failure (check run %d), then the dispatched suite's workflow_run (workflow_dispatch), then the counted suite's (pull_request)",
				o.pull.number, o.success.id, o.failure.id)
		} else {
			r.sendWorkflowRun(o.pull, o.head, manualRun)
			r.sendRun(o.pull, o.head, o.success)
			r.sendRun(o.pull, o.head, o.failure)
			r.sendWorkflowRun(o.pull, o.head, countedRun)
			r.note("#%d: posted the dispatched suite's workflow_run (workflow_dispatch), its success (check run %d), the counted failure (check run %d), then the counted suite's workflow_run (pull_request)",
				o.pull.number, o.success.id, o.failure.id)
		}
		orders[i] = o
	}
	for _, o := range orders {
		no := r.awaitCheck(o.issue, "k3", o.head, from, "the deliveries", "lower-id-result", isCIFailure(o.failure))
		r.note("read back: #%d: %s", o.pull.number, no)
		r.heldAs(o.issue, no, "lower-id-result")
		r.recordHolds(o.pull.number, o.head, "record", func(record statesRecord) string {
			return firstWrong(checkRunIs(record, statesCIJob, o.failure), eventIs(record, o.failure, "pull_request"),
				eventIs(record, o.success, "workflow_dispatch"), lacksRun(record, o.success))
		})
	}
	r.noSettlerRequests(from)
}

// rerunSameSuite is the row rerun-same-suite (the group's comment).
func (r *statesProof) rerunSameSuite() {
	issue := r.issues["rerun-same-suite"][0]
	from := time.Now()
	pull, head, _ := r.openFresh(issue)
	suite := nextID()
	first := ciRun(statesCIJob, "completed", "failure", suite)
	counted := workflowRun(suite, "pull_request", first)
	r.github.holds(head, first)
	r.github.holdsWorkflowRuns(head, counted)
	r.sendWorkflowRun(pull, head, counted)
	r.sendRun(pull, head, first)
	no := r.awaitCheck(issue, "k3", head, from, "the first run", "first-run", isCIFailure(first))
	r.note("read back: %s", no)

	rerun := ciRun(statesCIJob, "completed", "success", suite)
	r.github.holds(head, first, rerun)
	rerunAt := time.Now()
	r.sendRun(pull, head, rerun)
	r.note("posted acme-unit's rerun in suite %d, a success (check run %d, higher than %d)", suite, rerun.id, first.id)
	yes := r.awaitCheck(issue, "k3", head, rerunAt, "the rerun", "rerun-replaces", isCIYes(rerun))
	r.note("read back: %s", yes)
	r.heldAs(issue, yes, "rerun-replaces")
	r.recordHolds(pull.number, head, "record", func(record statesRecord) string {
		if candidates := record.candidates(statesCIJob); len(candidates) != 1 {
			return fmt.Sprintf("it holds %d candidates of acme-unit, want the rerun alone, its suite's newest run: %+v", len(candidates), candidates)
		}
		return firstWrong(checkRunIs(record, statesCIJob, rerun), eventIs(record, rerun, "pull_request"))
	})
	r.noSettlerRequests(from)
}

// rerunCountedSuite is the row rerun-counted-suite (the group's comment).
func (r *statesProof) rerunCountedSuite() {
	issue := r.issues["rerun-counted-suite"][0]
	from := time.Now()
	pull, head, _ := r.openFresh(issue)
	firstSuite := nextID()
	first := ciRun(statesCIJob, "completed", "failure", firstSuite)
	firstRun := workflowRun(firstSuite, "pull_request", first)
	r.github.holds(head, first)
	r.github.holdsWorkflowRuns(head, firstRun)
	r.sendWorkflowRun(pull, head, firstRun)
	r.sendRun(pull, head, first)
	no := r.awaitCheck(issue, "k3", head, from, "the first suite's failure", "first-run", isCIFailure(first))
	r.note("read back: %s", no)

	secondSuite := nextID()
	second := ciRun(statesCIJob, "completed", "success", secondSuite)
	secondRun := workflowRun(secondSuite, "push", second)
	r.github.holds(head, first, second)
	r.github.holdsWorkflowRuns(head, firstRun, secondRun)
	secondAt := time.Now()
	r.sendWorkflowRun(pull, head, secondRun)
	r.sendRun(pull, head, second)
	r.note("posted suite %d's workflow_run (push) and acme-unit's success there (check run %d, higher than %d)", secondSuite, second.id, first.id)
	yes := r.awaitCheck(issue, "k3", head, secondAt, "the other counted suite's success", "other-suite-replaces", isCIYes(second))
	r.note("read back: %s", yes)
	r.heldAs(issue, yes, "other-suite-replaces")
	r.recordHolds(pull.number, head, "record", func(record statesRecord) string {
		held, ok := record.SuiteRuns[statesCIJob][suiteOf(first)]
		if !ok || held.CheckRunID != uint64(first.id) {
			return fmt.Sprintf("it holds %+v (held %t) as suite %s's candidate of acme-unit, want run %d", held, ok, suiteOf(first), first.id)
		}
		return firstWrong(checkRunIs(record, statesCIJob, second), eventIs(record, second, "push"), eventIs(record, first, "pull_request"))
	})
	r.noSettlerRequests(from)
}

// lateClassification is the row late-classification (the group's comment).
func (r *statesProof) lateClassification() {
	issue := r.issues["late-classification"][0]
	from := time.Now()
	pull, head, _ := r.openFresh(issue)
	counted, manual := nextID(), nextID()
	failure := ciRun(statesCIJob, "completed", "failure", counted)
	success := ciRun(statesCIJob, "completed", "success", manual)
	countedRun, manualRun := workflowRun(counted, "pull_request", failure), workflowRun(manual, "workflow_dispatch", success)
	r.github.holds(head, failure, success)
	r.github.holdsWorkflowRuns(head, countedRun, manualRun)
	r.sendRun(pull, head, failure)
	r.sendRun(pull, head, success)
	r.note("posted acme-unit's failure (check run %d, suite %d) and its success (check run %d, suite %d), with no workflow_run of either suite", failure.id, counted, success.id, manual)
	yes := r.awaitCheck(issue, "k3", head, from, "the two runs", "basis", isCIYes(success))
	r.note("read back: %s, on the success while neither suite's event is known", yes)
	r.heldAs(issue, yes, "basis")

	classified := time.Now()
	r.sendWorkflowRun(pull, head, countedRun)
	r.sendWorkflowRun(pull, head, manualRun)
	r.note("posted suite %d's workflow_run (pull_request) and suite %d's (workflow_dispatch)", counted, manual)
	no := r.awaitCheck(issue, "k3", head, classified, "the classification", "revoked", isCIFailure(failure))
	r.note("read back: %s", no)
	r.heldAs(issue, no, "revoked")
	r.recordHolds(pull.number, head, "record", func(record statesRecord) string {
		return firstWrong(checkRunIs(record, statesCIJob, failure), eventIs(record, success, "workflow_dispatch"), lacksRun(record, success))
	})
	r.noSettlerRequests(from)
}

// unknownEvent is the row unknown-event (the group's comment).
func (r *statesProof) unknownEvent() {
	issue := r.issues["unknown-event"][0]
	from := time.Now()
	head := issue.head("opened")
	counted, unknown := nextID(), nextID()
	failure := ciRun(statesCIJob, "completed", "failure", counted)
	success := ciRun(statesCIJob, "completed", "success", unknown)
	countedRun := workflowRun(counted, "pull_request", failure)
	r.github.holds(head, failure, success)
	r.github.holdsWorkflowRuns(head, countedRun)
	opened := time.Now()
	pull := r.open(issue, head, backdated())
	r.note("opened #%d at %.12s (updated_at %s ago); GitHub holds acme-unit's failure (check run %d, suite %d, pull_request) and success (check run %d, suite %d, whose workflow run its listing does not name); no webhook of either reaches the listener",
		pull.number, head, statesBackdated, failure.id, counted, success.id, unknown)
	read := r.awaitPassRead(head, opened, statesWait, "recovery-read", "/check-runs")
	r.note("read back: the CI reconcile pass read the check runs of %.12s: %s", head, read)
	runs := r.awaitPassRead(head, opened, statesWait, "events-read", "/actions/runs")
	r.note("read back: the CI reconcile pass listed the workflow runs of %.12s: %s", head, runs)
	yes := r.awaitCheck(issue, "k3", head, read.at, "the pass's read", "unknown-counts", isCIYes(success))
	r.note("read back: %s, on the run whose suite's event is unknown", yes)
	line := r.awaitDispatchLog("suite-log", "ci reconcile counts check suites whose workflow event it could not learn", head, suiteOf(success))
	r.note("read back: Dispatch logged %s", line)

	classified := time.Now()
	r.sendWorkflowRun(pull, head, workflowRun(unknown, "workflow_dispatch", success))
	r.note("posted suite %d's workflow_run (workflow_dispatch)", unknown)
	no := r.awaitCheck(issue, "k3", head, classified, "the classification", "classified", isCIFailure(failure))
	r.note("read back: %s", no)
	r.heldAs(issue, no, "classified")
	r.recordHolds(pull.number, head, "record", func(record statesRecord) string {
		return firstWrong(checkRunIs(record, statesCIJob, failure), eventIs(record, success, "workflow_dispatch"), lacksRun(record, success))
	})
	r.noSettlerRequests(from)
}

// uncountedRunning is the row uncounted-running (the group's comment): its first part with the
// listener as the run starts it, verify off, and its second with verify on.
func (r *statesProof) uncountedRunning() {
	issue := r.issues["uncounted-running"][0]
	from := time.Now()
	pull, head, _ := r.openFresh(issue)
	counted := nextID()
	success := ciRun(statesCIJob, "completed", "success", counted)
	countedRun := workflowRun(counted, "pull_request", success)
	r.github.holds(head, success)
	r.github.holdsWorkflowRuns(head, countedRun)
	r.sendWorkflowRun(pull, head, countedRun)
	r.sendRun(pull, head, success)
	yes := r.awaitCheck(issue, "k3", head, from, "the counted success", "counted-yes", isCIYes(success))
	r.note("read back: %s", yes)
	r.heldAs(issue, yes, "counted-yes")
	// The settler can publish yes from the record before the listener's debounce lets its
	// settlement out, so the settlement is waited for: the absence after the uncounted suite counts
	// only once one came before it.
	for deadline := time.Now().Add(statesWait); len(r.bus.settlementsOf(pull.number, from)) == 0; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.fail("counted-yes", "UNKNOWN: no settlement of #%d reached the bus within %s, so an absence after the uncounted suite would say nothing", pull.number, statesWait)
		}
	}
	before, raw, held, err := r.readRecord(pull.number, head)
	if err != nil || !held {
		r.fail("record-unchanged", "read the CI record of #%d at %.12s before the uncounted suite: held %t, %v", pull.number, head, held, err)
	}
	r.note("the record before the uncounted suite: %s", raw)

	manual := nextID()
	running := ciRun(statesCIJob, "in_progress", "", manual)
	manualRun := workflowRun(manual, "workflow_dispatch", running)
	r.github.holds(head, success, running)
	r.github.holdsWorkflowRuns(head, countedRun, manualRun)
	runningAt := time.Now()
	r.sendWorkflowRun(pull, head, manualRun)
	r.sendRun(pull, head, running)
	r.note("posted suite %d's workflow_run in progress (workflow_dispatch), then acme-unit's check run %d in progress there", manual, running.id)
	time.Sleep(statesHold)
	if events := r.bus.statesOf(issue.key, "k3", head, runningAt); len(events) > 0 {
		r.fail("no-change", "k3 at %.12s was published again after the uncounted suite: %s", head, eventLines(events))
	}
	if settled := r.bus.settlementsOf(pull.number, runningAt); len(settled) > 0 {
		r.fail("no-change", "the listener published %d settlements of #%d after the uncounted suite, first on %s", len(settled), pull.number, settled[0].subject)
	}
	r.stayed(issue, "k3", head, runningAt, "no-change", "yes")
	r.recordHolds(pull.number, head, "record-unchanged", func(after statesRecord) string {
		return firstWrong(eventIs(after, running, "workflow_dispatch"), recordMoved(before, after))
	})
	r.note("read back: no state and no settlement after the uncounted suite; the record's generation, settled snapshot, last event's time, runs, suites and statuses are as before, and it holds suite %d's event workflow_dispatch", manual)

	r.withVerifyingListener(func() { r.uncountedRunningVerified(r.issues["uncounted-running"][1]) })
	r.noSettlerRequests(from)
}

// uncountedRunningVerified is uncounted-running's second part, with the listener's verify on: a
// workflow_dispatch suite runs at the head while the counted suite's run completes, so the
// settlement waits on Dispatch's verify read of the head, whose check suites hold the running
// uncounted suite (judgeSuites).
func (r *statesProof) uncountedRunningVerified(issue *statesIssue) {
	pull, head, _ := r.openFresh(issue)
	counted, manual := nextID(), nextID()
	countedRunning := ciRun(statesCIJob, "in_progress", "", counted)
	countedRun := workflowRun(counted, "pull_request", countedRunning)
	r.github.holds(head, countedRunning)
	r.github.holdsWorkflowRuns(head, countedRun)
	r.sendWorkflowRun(pull, head, countedRun)
	r.sendRun(pull, head, countedRunning)
	before := r.recordHolds(pull.number, head, "verified-uncounted-unchanged", func(record statesRecord) string {
		return firstWrong(checkRunIs(record, statesCIJob, countedRunning), eventIs(record, countedRunning, "pull_request"))
	})
	r.note("posted suite %d's workflow_run (pull_request) and acme-unit's check run %d there, both in progress; the record holds them", counted, countedRunning.id)

	running := ciRun(statesCIJob, "in_progress", "", manual)
	manualRun := workflowRun(manual, "workflow_dispatch", running)
	r.github.holds(head, countedRunning, running)
	r.github.holdsWorkflowRuns(head, countedRun, manualRun)
	r.sendWorkflowRun(pull, head, manualRun)
	r.sendRun(pull, head, running)
	r.note("posted suite %d's workflow_run in progress (workflow_dispatch), then acme-unit's check run %d in progress there", manual, running.id)
	time.Sleep(statesHold)
	r.recordHolds(pull.number, head, "verified-uncounted-unchanged", func(after statesRecord) string {
		return firstWrong(eventIs(after, running, "workflow_dispatch"), lacksRun(after, running), recordMoved(before, after))
	})
	r.note("read back: the uncounted suite moved neither the record's generation, settled snapshot and last event's time nor its runs; it holds suite %d's event workflow_dispatch", manual)

	done := countedRunning
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	countedDone := countedRun
	countedDone.status, countedDone.conclusion = "completed", "success"
	r.github.holds(head, done, running)
	r.github.holdsWorkflowRuns(head, countedDone, manualRun)
	completed := time.Now()
	r.sendRun(pull, head, done)
	r.sendWorkflowRun(pull, head, countedDone)
	r.note("acme-unit's check run %d completed, a success, while suite %d (workflow_dispatch) still runs, as GitHub's check suites of the head answer", done.id, manual)
	read := r.awaitPassRead(head, completed, statesWait, "verify-answer", "/check-suites")
	r.note("read back: Dispatch read the check suites of %.12s after the completion: %s", head, read)
	settlement, settled := r.awaitSettlement(pull.number, head, completed, "the counted run's completion", "verify-answer")
	if settled.VerifiedRev == 0 {
		r.fail("verify-answer", "the record settled at generation %d holds no verified revision: no verify answer stands behind the settlement", settled.Generation)
	}
	summary := settlement.summary
	want := []statesSummaryRun{{Name: statesCIJob, ID: uint64(done.id), Conclusion: "success"}}
	if !slices.Equal(summary.CheckRuns, want) || summary.Running.Count != 0 || !slices.Equal(summary.Passed.Checks, []string{statesCIJob}) {
		r.fail("verify-answer", "the settlement's summary names %+v, want acme-unit's check run %d alone, a success, and nothing running", summary, done.id)
	}
	r.note("read back: the listener settled #%d at generation %d, snapshot %.12s, after Dispatch's verify answer (verified revision %d): %+v", pull.number, summary.Generation, summary.Snapshot, settled.VerifiedRev, summary)
	yes := r.awaitCheck(issue, "k3", head, completed, "the counted run's completion", "verify-answer", isCIYes(done))
	r.note("read back: %s", yes)
	r.heldAs(issue, yes, "verify-answer")

	another := ciRun(statesCIJob, "in_progress", "", manual)
	r.github.holds(head, done, running, another)
	anotherAt := time.Now()
	r.sendRun(pull, head, another)
	r.note("posted another check run of suite %d (workflow_dispatch) in progress, %d", manual, another.id)
	time.Sleep(statesHold)
	if later := r.bus.settlementsOf(pull.number, anotherAt); len(later) > 0 {
		r.fail("verified-uncounted-unchanged", "the listener published %d settlements of #%d after the uncounted suite's new run", len(later), pull.number)
	}
	r.stayed(issue, "k3", head, anotherAt, "verified-uncounted-unchanged", "yes")
	r.recordHolds(pull.number, head, "verified-uncounted-unchanged", func(after statesRecord) string {
		return firstWrong(lacksRun(after, another), recordMoved(settled, after))
	})
	r.note("read back: the uncounted suite's new run moved neither the settled record's generation, settled snapshot and last event's time nor its runs, and no settlement or state followed it")
}

// recordMoved is "" where after holds before's generation, settled snapshot, last event's time,
// runs, candidates, suites and statuses; else what moved.
func recordMoved(before, after statesRecord) string {
	switch {
	case after.Generation != before.Generation:
		return fmt.Sprintf("its generation moved from %d to %d", before.Generation, after.Generation)
	case after.SettledHash != before.SettledHash:
		return fmt.Sprintf("its settled snapshot moved from %q to %q", before.SettledHash, after.SettledHash)
	case after.LastEventAt != before.LastEventAt:
		return fmt.Sprintf("its last event's time moved from %d to %d", before.LastEventAt, after.LastEventAt)
	case fmt.Sprint(after.Checks) != fmt.Sprint(before.Checks) || fmt.Sprint(after.SuiteRuns) != fmt.Sprint(before.SuiteRuns):
		return fmt.Sprintf("its runs moved from %v %v to %v %v", before.Checks, before.SuiteRuns, after.Checks, after.SuiteRuns)
	case fmt.Sprint(after.Suites) != fmt.Sprint(before.Suites) || fmt.Sprint(after.Statuses) != fmt.Sprint(before.Statuses):
		return fmt.Sprintf("its suites or statuses moved from %v %v to %v %v", before.Suites, before.Statuses, after.Suites, after.Statuses)
	}
	return ""
}

// oldRecordRepaired is the row old-record-repaired (the group's comment).
func (r *statesProof) oldRecordRepaired() {
	issue := r.issues["old-record-repaired"][0]
	from := time.Now()
	head := issue.head("opened")
	counted, manual := nextID(), nextID()
	failure := ciRun(statesCIJob, "completed", "failure", counted)
	success := ciRun(statesCIJob, "completed", "success", manual)
	r.github.holds(head, failure, success)
	r.github.holdsWorkflowRuns(head, workflowRun(counted, "pull_request", failure), workflowRun(manual, "workflow_dispatch", success))
	r.putRecord(issue.number, head, legacyRecord(issue.number, head, map[string]any{
		statesCIJob: map[string]any{
			"name": statesCIJob, "check_run_id": success.id, "url": fmt.Sprintf("https://github.com/%s/runs/%d", liveRepo, success.id),
			"status": "completed", "conclusion": "success", "observed_at": success.completedAt.UTC().Format(time.RFC3339),
			"app_id": strconv.Itoa(statesActionsApp),
		},
	}, nil))
	r.note("wrote the record of #%d at %.12s as the release before wrote it: acme-unit's run is check run %d, the success of suite %d (workflow_dispatch), with no suite and no webhook mark",
		issue.number, head, success.id, manual)
	opened := time.Now()
	pull := r.open(issue, head, time.Now().Add(-(statesUnreadGrace - statesDueSoon)))
	r.note("opened #%d at %.12s (updated_at %s ago, so the CI reconcile pass takes it up %s on); GitHub holds the success and acme-unit's failure (check run %d, suite %d, pull_request), and lists both suites' events",
		pull.number, head, statesUnreadGrace-statesDueSoon, statesDueSoon, failure.id, counted)
	legacy := r.awaitCheck(issue, "k3", head, from, "the opened delivery", "legacy-yes", isCIYes(success))
	r.note("read back: %s, from the record the release before wrote", legacy)
	read := r.awaitPassRead(head, opened, statesWait+statesDueSoon, "recovery-read", "/check-runs")
	r.note("read back: the CI reconcile pass read the check runs of %.12s: %s", head, read)
	if legacy.at.After(read.at) {
		r.fail("legacy-yes", "UNKNOWN: the record's yes (%s) came after the pass's read, so it may not be the old record's", legacy)
	}
	repaired := r.awaitCheck(issue, "k3", head, read.at, "the pass's read", "repaired", isCIFailure(failure))
	r.note("read back: %s", repaired)
	r.heldAs(issue, repaired, "repaired")
	r.recordHolds(pull.number, head, "record", func(record statesRecord) string {
		return firstWrong(checkRunIs(record, statesCIJob, failure), eventIs(record, failure, "pull_request"),
			eventIs(record, success, "workflow_dispatch"), lacksRun(record, success))
	})
	r.noSettlerRequests(from)
}
