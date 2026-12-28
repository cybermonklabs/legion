// check_states_ci_select_test.go holds the settler's reads of a record that lacks what the
// selection needs (cichecks.Select): a GitHub Actions suite the record holds no completion of, and a
// suite whose completion counts more runs than the record holds. The settler reads such a check
// unread, decides it once the lane's delivery of what was missing lands, and asks GitHub nothing.
// The rig is check_states_test.go's.
package api

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	ciAttemptStartedAt = "2026-11-12T09:50:00Z"
	ciRunStartedAt     = "2026-11-12T09:51:00Z"
)

func settlerCIOf(t *testing.T, rig *checkStatesRig, number int, sha string) *model.CheckCI {
	t.Helper()
	answers, err := checkStatesCIAt(t.Context(), cievents.StoreReader{Queryer: rig.database.Pool}, cievents.DispatchChecks{},
		checkStateHead{repo: ciJobRepository, sha: sha, checks: []displaymodel.CheckBlock{stateCheckBlock("k3", checkStatesJob)},
			pullRequests: []checkStatePullRequest{{number: number}}})
	if err != nil {
		t.Fatalf("the settler's read of #%d at %.7s: %v", number, sha, err)
	}
	return answers["k3"].ci
}

func shortSuite(t *testing.T, rig *checkStatesRig, sha string, id int64) {
	t.Helper()
	rig.ci.actionsRun(ciJobRepository, sha, checkStatesJob, id, id, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.ci.w().Suite(cieventstest.Suite{Repo: ciJobRepository, SHA: sha, ID: id, Count: 2, RunID: id, Attempt: 1,
		Path: ciWorkflowPath, Event: "pull_request", StartedAt: ciTime(t, ciAttemptStartedAt)})
}

// TestTheSettlerReadsUnreadWhereTheRecordLacksASuite: #70 is open at H1, and Dispatch's CI record
// holds k3's run, a success of GitHub Actions in suite 501, with no completion of that suite and no
// workflow run of it. The settle publishes k3 unknown for read_failed, its detail naming suite 501.
// Once the suite's workflow_run and check_suite deliveries land, their batch marks ACME-1 and the
// settle publishes k3 yes. A run of acme-lint in suite 502, with no delivery of its suite, then
// changes nothing of k3, which the gap of suite 502 does not touch. It fails where the settler
// reads a run whose suite the record lacks as its conclusion (k3 yes at once), and where the gap of
// suite 502 is read as a mark of the whole head (k3 moves back to unknown).
func TestTheSettlerReadsUnreadWhereTheRecordLacksASuite(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "suite 501 has no facts", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	if ci := settlerCIOf(t, rig, 70, eachHeadH1); ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "501") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed naming suite 501", ci.State, ci.Case, ci.Detail)
	}

	rig.ci.workflowRun(ciJobRepository, eachHeadH1, 501, ciWorkflowPath, "pull_request", 7501, 1, ciAttemptStartedAt)
	wantCISuccess(t, "suite 501's delivery landed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)

	rig.ci.actionsRun(ciJobRepository, eachHeadH1, "acme-lint", 902, 502, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	if events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", eventLines(events))
	}
	wantPublished(t, "acme-lint's run in suite 502", rig, "k3", ciJobRepository, eachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
}

// TestTheSettlerReadsUnreadWhereTheRunsAreNotWhole: #70 is open at H1, and Dispatch's CI record
// holds k3's run, a success in suite 901, whose completion counts two runs while the record holds
// one (shortSuite): the record does not hold every run of the suite, and the one it lacks may be
// k3's fail. The settle publishes k3 unknown for read_failed, its detail saying the suite counts
// more runs than the record holds. Once the delivery of the suite's other run, acme-lint's, lands,
// its batch marks ACME-1, and the next settle decides k3 from the record alone and publishes it
// yes. It fails where the settler takes the record's run of k3 whatever the record lacks (k3 yes
// at once).
func TestTheSettlerReadsUnreadWhereTheRunsAreNotWhole(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	shortSuite(t, rig, eachHeadH1, 901)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "runs not whole", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	if ci := settlerCIOf(t, rig, 70, eachHeadH1); ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "counts more runs") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed saying suite 901 counts more runs than the record holds", ci.State, ci.Case, ci.Detail)
	}

	rig.ci.actionsRun(ciJobRepository, eachHeadH1, "acme-lint", 902, 901, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	if marks := dueMarksHeld(t, rig.database, rig.issue); marks == 0 {
		t.Fatalf("the delivery of suite 901's other run left no mark of %s", rig.issue)
	}
	wantCISuccess(t, "the suite's other run landed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	if logged := rig.github.logged(); len(logged) != 0 {
		t.Fatalf("the settles asked GitHub %v, want nothing", logged)
	}
}

// TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecides: #70 is open at H1, and Dispatch's CI
// record holds two runs of k3's job, each a pull_request run of a workflow file of its own with its
// suite's workflow_run and check_suite deliveries: a success in suite 501 of workflow run 7501 and a
// failure in suite 502 of workflow run 7502. No run decides, and the settler's detail names each run
// with its workflow run.
func TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecides(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.ci.workflowRun(ciJobRepository, eachHeadH1, 501, ciWorkflowPath, "pull_request", 7501, 1, ciAttemptStartedAt)
	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 902, 502, "completed", "failure", ciRunStartedAt, ciRunCompletedAt)
	rig.ci.workflowRun(ciJobRepository, eachHeadH1, 502, ".github/workflows/nightly.yaml", "pull_request", 7502, 1, ciAttemptStartedAt)
	ci := settlerCIOf(t, rig, 70, eachHeadH1)
	if !strings.Contains(ci.Detail, "(workflow run 7501, success,") || !strings.Contains(ci.Detail, "(workflow run 7502, failure,") {
		t.Fatalf("k3 reads %s/%s %q, want a detail naming workflow run 7501's success and workflow run 7502's failure", ci.State, ci.Case, ci.Detail)
	}
}

// TestTheSettlerSendsGitHubNoRequest: the settler's process holds a GitHub App key, and its GitHub
// answers every request 500 and logs it (gitHubTrap). One settle reads three open heads: #70 at
// H1, whose record lacks the completion of k3's suite; #71 at H2, whose record holds a suite that
// counts more runs than it holds (shortSuite); and #72 at H3, whose record holds all the selection
// needs. It publishes k3 unknown for read_failed at H1 and H2 and yes at H3, and GitHub logs no
// request: the settler lists no workflow run and reads no check run, whatever the record lacks. It
// fails at a settler that reads GitHub where the record lacks a fact.
func TestTheSettlerSendsGitHubNoRequest(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	shortSuite(t, rig, eachHeadH2, 902)
	rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 903, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH2, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 72, eachHeadH3, "open", rig.issue)
	events := settleOwed(t, rig)
	wantEvents(t, "a suite with no facts", eventsOfCheck(events, "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	wantEvents(t, "runs not whole", eventsOfCheck(events, "k3", eachHeadH2), stateWant{"k3", eachHeadH2, "unknown", "read_failed"})
	wantCISuccess(t, "a record that holds all", eventsOfCheck(events, "k3", eachHeadH3), eachHeadH3)
	if logged := rig.github.logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}
}

// TestTheSettlerReadsTheMapItsHeadsRepositoryNames: ACME-1's repository's CI checks map, in force
// through its head row, gives k3's acme-unit the names acme-unit / a and acme-unit / b in its
// place. #70 is open at H1, whose record holds a success of each of the two in a suite of its own,
// with its delivery, and no run of acme-unit: the settle publishes k3 yes, through the map, as the
// results read decides it, and a settle reads the maps in one statement. Once the version in force
// is one whose entries do not decode, the read of the settle's maps fails, and the next settle
// publishes k3 unknown for read_failed and leaves a mark to read again. It fails at a settler that
// reads no map.
func TestTheSettlerReadsTheMapItsHeadsRepositoryNames(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	storeCIChecksMap(t, rig.database, ciJobRepository, ciMapCommit, nil, nil, map[string][]string{checkStatesJob: {"acme-unit / a", "acme-unit / b"}})
	rig.ci.webhook(ciJobRepository, eachHeadH1, "acme-unit / a", 901, "completed", "success", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH1, "acme-unit / b", 902, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantCISuccess(t, "the mapped runs passed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	counted, statements := rig.countedSettler(t, "a counted settle")
	rig.owe(t, rig.issue)
	since := statements.mark()
	settleBy(t, rig, counted)
	if reads := ciMapReads(statements, since); reads != 1 {
		t.Fatalf("a settle sent %d statements that read the CI checks maps, want 1", reads)
	}

	rig.exec(t, `update ci_check_maps set entries = jsonb_build_object($2::text, jsonb_build_array(5)) where repo = $1`, ciJobRepository, checkStatesJob)
	rig.owe(t, rig.issue)
	read := markIDs(marksHeld(t, rig.database, rig.issue))
	settleBy(t, rig, rig.settler)
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); !held || row.state != "unknown" || row.reason != "read_failed" {
		t.Fatalf("k3 at H1 is %+v (held %t) once the map does not decode, want unknown for read_failed", row, held)
	}
	left := marksHeld(t, rig.database, rig.issue)
	if len(left) != 1 || slices.Contains(read, left[0].id) {
		t.Fatalf("the settle left the marks %+v of the read ones %v, want one new mark to read the map again", left, read)
	}
}

func wholeReadAsked(t *testing.T, rig *checkStatesRig, number int) string {
	t.Helper()
	var sha *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`,
		ciJobRepository, number).Scan(&sha); err != nil {
		t.Fatalf("read #%d's request for a whole read: %v", number, err)
	}
	if sha == nil {
		return ""
	}
	return *sha
}

func listenerSettlerCIOf(t *testing.T, rig *checkStatesRig, number int, sha, wholeRead string) (*model.CheckCI, ciWholeReads) {
	t.Helper()
	answers, _, whole, err := checkStatesListenerCIAt(t.Context(), rig.listener.reader, checkStateHead{repo: ciJobRepository, sha: sha,
		checks:       []displaymodel.CheckBlock{stateCheckBlock("k3", checkStatesJob)},
		pullRequests: []checkStatePullRequest{{number: number, wholeRead: wholeRead}}})

	if err != nil {
		t.Fatalf("the settler's read of #%d at %.7s: %v", number, sha, err)
	}
	return answers["k3"].ci, whole
}

func rewriteAsBuildBefore(t *testing.T, rig *checkStatesRig, number int, sha string) {
	t.Helper()
	key := cistore.Key(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha)
	entry, err := rig.listener.bucket().Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the record of #%d: %v", number, err)
	}
	var record map[string]any
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the record of #%d: %v", number, err)
	}
	delete(record, "runs")
	delete(record, "runs_whole")
	delete(record, "suite_facts")
	checks, _ := record["checks"].(map[string]any)
	for _, check := range checks {
		run, _ := check.(map[string]any)
		delete(run, "suite_id")
		delete(run, "started_at")
		delete(run, "completed_at")
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode the record of #%d: %v", number, err)
	}
	if _, err := rig.listener.bucket().Update(testnats.Context(t), key, encoded, entry.Revision()); err != nil {
		t.Fatalf("write the record of #%d as the build before: %v", number, err)
	}
}

// TestTheSettlerReadsUnreadWhereTheRecordLacksASuiteInLegacyMode: #70 is open at H1, and the listener's record
// holds k3's run, a success of GitHub Actions in suite 501, with no workflow_run delivery of that
// suite. The settle publishes k3 unknown for read_failed, its detail naming suite 501, and asks for
// a whole read of H1 on #70's row. Once the delivery lands, a pull_request run, the next settle
// publishes k3 yes and clears the request. A run of acme-lint in suite 502, with no delivery, then
// changes nothing of k3, which needs no suite but 501, and the settle asks no whole read for it;
// a request another issue's settle left on the row stands, since the record no longer holds every
// suite of its runs; once 502's delivery lands, the settle clears it. A request set between a
// settle's read of the row and its write stands too: that settle read no request to clear. #71,
// open at H2, holds a run of k3's job in suite 503, which the CI reconcile's listing of the head's
// workflow runs did not give: k3 reads unread there, its detail naming the listing. It fails at
// main, whose settler takes the record's run of k3 and reads no suite.
func TestTheSettlerReadsUnreadWhereTheRecordLacksASuiteInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name := ciSettlementOwner, ciSettlementName
	rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "suite 501 has no facts", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q, want H1", asked)
	}
	if ci, _ := listenerSettlerCIOf(t, rig, 70, eachHeadH1, eachHeadH1); ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "501") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed naming suite 501", ci.State, ci.Case, ci.Detail)
	}

	rig.listener.workflowRun(owner, name, 70, eachHeadH1, 501, ciWorkflowPath, "pull_request", 7501, 1, ciAttemptStartedAt)
	rig.owe(t, rig.issue)
	wantCISuccess(t, "suite 501's delivery landed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q once the record holds every suite, want none", asked)
	}

	rig.listener.actionsRun(owner, name, 70, eachHeadH1, "acme-lint", 902, 502, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.owe(t, rig.issue)
	if events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", eventLines(events))
	}
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q while suite 502, which no check of the issue needs, has no facts, want none", asked)
	}
	rig.exec(t, `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 70`, ciJobRepository)
	rig.owe(t, rig.issue)
	if events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", eventLines(events))
	}
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q while suite 502 has no facts, want H1, the request another settle left", asked)
	}
	rig.listener.workflowRun(owner, name, 70, eachHeadH1, 502, ".github/workflows/lint.yaml", "pull_request", 7502, 1, ciAttemptStartedAt)
	rig.owe(t, rig.issue)
	settleOwed(t, rig)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q once suite 502's delivery landed, want none", asked)
	}

	overtaken := rig.settlerOf(t, rig.served.deps, "a settle a request overtakes", checkStatesHooks{afterCompute: func(string) {
		rig.exec(t, `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 70`, ciJobRepository)
	}})
	rig.owe(t, rig.issue)
	settleBy(t, rig, overtaken)
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q after a request landed between the settle's read of it and its write, want H1", asked)
	}

	rig.listener.actionsRun(owner, name, 71, eachHeadH2, checkStatesJob, 903, 503, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	listed := contracts.CIHead{Owner: owner, Repo: name, Number: "71", SHA: eachHeadH2}
	if _, err := rig.listener.writer().RecordWorkflowRuns(testnats.Context(t), listed, nil, nil); err != nil {
		t.Fatalf("the listing of #71's workflow runs: %v", err)
	}
	if ci, _ := listenerSettlerCIOf(t, rig, 71, eachHeadH2, ""); ci.Case != ciCaseReadFailed ||
		!strings.Contains(ci.Detail, "listing of the head's workflow runs did not give check suite 503") {
		t.Fatalf("k3 at H2 reads %s/%s %q, want unread for read_failed naming the listing that did not give suite 503", ci.State, ci.Case, ci.Detail)
	}
}

// TestTheSettlerReadsUnreadWhereTheRunsAreNotWholeInLegacyMode: #70 is open at H1, whose record the head's
// listener made with k3's run in progress; a writer of the build before then writes the record
// once, dropping its runs member and whole mark, and the head's listener writes the run's success,
// with its suite's delivery, once more. The settle publishes k3 unknown for read_failed, its detail
// saying the runs are not whole, and asks for a whole read of H1 on #70's row. Once the CI
// reconcile's whole read writes the head's runs and workflow runs (cistore.Writer.RecordHeadRuns,
// RecordWorkflowRuns), the next settle publishes k3 yes and clears the request. It fails at main,
// whose settler takes the record's run of k3 whatever its record lost.
func TestTheSettlerReadsUnreadWhereTheRunsAreNotWholeInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name := ciSettlementOwner, ciSettlementName
	rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "in_progress", "", ciRunStartedAt)
	rewriteAsBuildBefore(t, rig, 70, eachHeadH1)
	rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	if st := rig.listener.state(owner, name, 70, eachHeadH1); st.RunsWhole {
		t.Fatalf("the record of #70 is whole after the build before wrote it, want it not whole")
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "runs not whole", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q, want H1", asked)
	}
	if ci, _ := listenerSettlerCIOf(t, rig, 70, eachHeadH1, eachHeadH1); ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "whole") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed saying the runs are not whole", ci.State, ci.Case, ci.Detail)
	}

	head := contracts.CIHead{Owner: owner, Repo: name, Number: "70", SHA: eachHeadH1}
	writer := rig.listener.writer()
	if _, err := writer.RecordWorkflowRuns(testnats.Context(t), head, []contracts.SuiteEventObservation{{Owner: owner, Repo: name,
		Number: "70", SHA: eachHeadH1, SuiteID: "901", Event: "pull_request", Path: ciWorkflowPath, RunID: "901", Attempt: 1,
		RunStartedAt: ciAttemptStartedAt}}, []string{"901"}); err != nil {
		t.Fatalf("the whole read's workflow runs: %v", err)
	}
	if _, err := writer.RecordHeadRuns(testnats.Context(t), head, []contracts.CIObservation{{Owner: owner, Repo: name, Number: "70",
		SHA: eachHeadH1, CheckName: checkStatesJob, CheckRunID: 901, Status: "completed", Conclusion: "success",
		ObservedAt: ciRunCompletedAt, StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt,
		AppID: contracts.GithubActionsAppID, SuiteID: "901"}}); err != nil {
		t.Fatalf("the whole read's check runs: %v", err)
	}
	rig.owe(t, rig.issue)
	wantCISuccess(t, "the whole read", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q after the whole read, want none", asked)
	}
}

// TestTheSettlerAsksNoWholeReadAtAFormerHead: #70 opens at H1, whose runs a writer of the build
// before left not whole, and a settle asks a whole read of H1 in one statement. Once #70 moves to
// H2, the settle that reads H1 as #70's former head, its runs still not whole, sends no statement
// that asks a whole read: a request names a current head alone.
func TestTheSettlerAsksNoWholeReadAtAFormerHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name := ciSettlementOwner, ciSettlementName
	rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	rewriteAsBuildBefore(t, rig, 70, eachHeadH1)
	counted, statements := rig.countedSettler(t, "a counted settle")
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	since := statements.mark()
	settleOwedBy(t, rig.database, counted)
	if asks := ciWholeReadAsks(statements, since); asks != 1 {
		t.Fatalf("the settle of #70 at H1, whose runs are not whole, sent %d statements that ask a whole read, want 1", asks)
	}

	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	since = statements.mark()
	settleOwedBy(t, rig.database, counted)
	if asks := ciWholeReadAsks(statements, since); asks != 0 {
		t.Fatalf("the settle that read H1 as #70's former head sent %d statements that ask a whole read, want none", asks)
	}
}

// TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecidesInLegacyMode: #70 is open at H1, whose record holds two
// runs of k3's job, each a pull_request run of a workflow file of its own with its delivery: a
// success in suite 501 of workflow run 7501 and a failure in suite 502 of workflow run 7502. No run
// decides, and the settler's detail names each run with its workflow run.
func TestTheSettlerNamesEachRunsWorkflowRunWhereNoneDecidesInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name := ciSettlementOwner, ciSettlementName
	rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.listener.workflowRun(owner, name, 70, eachHeadH1, 501, ciWorkflowPath, "pull_request", 7501, 1, ciAttemptStartedAt)
	rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 902, 502, "completed", "failure", ciRunStartedAt, ciRunCompletedAt)
	rig.listener.workflowRun(owner, name, 70, eachHeadH1, 502, ".github/workflows/nightly.yaml", "pull_request", 7502, 1, ciAttemptStartedAt)
	ci, _ := listenerSettlerCIOf(t, rig, 70, eachHeadH1, "")
	if !strings.Contains(ci.Detail, "(workflow run 7501, success,") || !strings.Contains(ci.Detail, "(workflow run 7502, failure,") {
		t.Fatalf("k3 reads %s/%s %q, want a detail naming workflow run 7501's success and workflow run 7502's failure", ci.State, ci.Case, ci.Detail)
	}
}

// TestTheSettlerSendsGitHubNoRequestInLegacyMode: the settler's process holds a GitHub App key, and its GitHub
// answers every request 500 and logs it (gitHubTrap). One settle reads three open heads: #70 at
// H1, whose record lacks the facts of k3's suite; #71 at H2, whose runs a writer of the build
// before left not whole; and #72 at H3, whose record holds all the selection needs. It publishes k3
// unknown for read_failed at H1 and H2 and yes at H3, and GitHub logs no request: the settler lists
// no workflow run and reads no check run, whatever the record lacks. It fails at main, whose
// settler reads no suite.
func TestTheSettlerSendsGitHubNoRequestInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name := ciSettlementOwner, ciSettlementName
	rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.listener.webhook(owner, name, 71, eachHeadH2, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
	rewriteAsBuildBefore(t, rig, 71, eachHeadH2)
	rig.listener.webhook(owner, name, 72, eachHeadH3, checkStatesJob, 903, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH2, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 72, eachHeadH3, "open", rig.issue)
	events := settleOwed(t, rig)
	wantEvents(t, "a suite with no facts", eventsOfCheck(events, "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	wantEvents(t, "runs not whole", eventsOfCheck(events, "k3", eachHeadH2), stateWant{"k3", eachHeadH2, "unknown", "read_failed"})
	wantCISuccess(t, "a record that holds all", eventsOfCheck(events, "k3", eachHeadH3), eachHeadH3)
	if logged := rig.github.logged(); len(logged) != 0 {
		t.Fatalf("the settle asked GitHub %v, want nothing", logged)
	}
}

// TestTheSettlerReadsTheMapItsHeadsRepositoryNamesInLegacyMode: ACME-1's repository's CI checks map, in force
// through its head row, gives k3's acme-unit the names acme-unit / a and acme-unit / b in its
// place. #70 is open at H1, whose record holds a success of each of the two in a suite of its own,
// with its delivery, and no run of acme-unit: the settle publishes k3 yes, through the map, as the
// results read decides it, and a settle reads the maps in one statement. Once the version in force
// is one whose entries do not decode, the read of the settle's maps fails, and the next settle
// publishes k3 unknown for read_failed and leaves a mark to read again. It fails at main, whose
// settler reads no map.
func TestTheSettlerReadsTheMapItsHeadsRepositoryNamesInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name := ciSettlementOwner, ciSettlementName
	storeCIChecksMap(t, rig.database, ciJobRepository, ciMapCommit, nil, nil, map[string][]string{checkStatesJob: {"acme-unit / a", "acme-unit / b"}})
	rig.listener.webhook(owner, name, 70, eachHeadH1, "acme-unit / a", 901, "completed", "success", ciRunCompletedAt)
	rig.listener.webhook(owner, name, 70, eachHeadH1, "acme-unit / b", 902, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantCISuccess(t, "the mapped runs passed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	counted, statements := rig.countedSettler(t, "a counted settle")
	rig.owe(t, rig.issue)
	since := statements.mark()
	settleBy(t, rig, counted)
	if reads := ciMapReads(statements, since); reads != 1 {
		t.Fatalf("a settle sent %d statements that read the CI checks maps, want 1", reads)
	}

	rig.exec(t, `update ci_check_maps set entries = jsonb_build_object($2::text, jsonb_build_array(5)) where repo = $1`, ciJobRepository, checkStatesJob)
	rig.owe(t, rig.issue)
	read := markIDs(marksHeld(t, rig.database, rig.issue))
	settleBy(t, rig, rig.settler)
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k3"); !held || row.state != "unknown" || row.reason != "read_failed" {
		t.Fatalf("k3 at H1 is %+v (held %t) once the map does not decode, want unknown for read_failed", row, held)
	}
	left := marksHeld(t, rig.database, rig.issue)
	if len(left) != 1 || slices.Contains(read, left[0].id) {
		t.Fatalf("the settle left the marks %+v of the read ones %v, want one new mark to read the map again", left, read)
	}
}

func ciWholeReadAsks(counter *statementCounter, since int) int {
	counter.mu.Lock()
	defer counter.mu.Unlock()
	asks := 0
	for _, statement := range counter.sent[since:] {
		if strings.Contains(statement.sql, "set ci_read_whole_sha = v.sha") {
			asks++
		}
	}
	return asks
}
