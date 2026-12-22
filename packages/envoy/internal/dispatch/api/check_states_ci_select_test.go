// check_states_ci_select_test.go holds the settler's reads of a record that lacks what the
// selection needs (cichecks.Select): a GitHub Actions suite the record holds no completion of, and a
// suite whose completion counts more runs than the record holds. The settler reads such a check
// unread, decides it once the lane's delivery of what was missing lands, and asks GitHub nothing.
// The rig is check_states_test.go's.
package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ciAttemptStartedAt is when the attempt of the suites of these tests started, and ciRunStartedAt
// when their runs started: after their attempt and before they completed (ciRunCompletedAt).
const (
	ciAttemptStartedAt = "2026-11-12T09:50:00Z"
	ciRunStartedAt     = "2026-11-12T09:51:00Z"
)

// settlerCIOf is the settler's read of k3 at sha, the current head of #number: its `ci` member.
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

// shortSuite writes k3's job's run, a success of GitHub Actions in suite id of the rig's repository
// at sha, and that suite completed whole but for its count: its one attempt, a pull_request run of
// ciWorkflowPath, and a completion that counts two runs while the record holds one, as GitHub's
// completion reads where a delivery of the suite's other run has not landed (cievents.Suite.Short,
// which the store function ci_suite_short computes).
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
