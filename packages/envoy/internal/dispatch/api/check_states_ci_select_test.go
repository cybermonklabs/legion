// check_states_ci_select_test.go holds the settler's reads of a record that lacks what the
// selection needs (cichecks.Select): a GitHub Actions suite with no facts, and runs that are not
// whole. The settler reads such a check unread, asks the CI reconcile for a whole read of a current
// head on the pull request's row (pull_request_heads.ci_read_whole_sha), clears that request once
// the record is whole and holds every suite of its runs, and asks GitHub nothing. The rig is
// check_states_test.go's.
package api

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ciAttemptStartedAt is when the attempt of the suites of these tests started, and ciRunStartedAt
// when their runs started: after their attempt and before they completed (ciRunCompletedAt).
const (
	ciAttemptStartedAt = "2026-11-12T09:50:00Z"
	ciRunStartedAt     = "2026-11-12T09:51:00Z"
)

// wholeReadAsked is the commit #number's row asks a whole read of (ci_read_whole_sha), "" for none.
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

// settlerCIOf is the settler's read of k3 at sha, the current head of #number whose row asks a
// whole read of wholeRead: its `ci` member and what it asks of the CI reconcile.
func settlerCIOf(t *testing.T, rig *checkStatesRig, number int, sha, wholeRead string) (*model.CheckCI, ciWholeReads) {
	t.Helper()
	answers, _, whole, err := checkStatesCIAt(t.Context(), rig.ci.reader, checkStateHead{repo: ciJobRepository, sha: sha,
		checks:       []displaymodel.CheckBlock{stateCheckBlock("k3", checkStatesJob)},
		pullRequests: []checkStatePullRequest{{number: number, wholeRead: wholeRead}}})
	if err != nil {
		t.Fatalf("the settler's read of #%d at %.7s: %v", number, sha, err)
	}
	return answers["k3"].ci, whole
}

// rewriteAsBuildBefore writes the record of #number at sha again as a listener or a Dispatch of the
// build before this one does: it decodes the record with encoding/json, which ignores the members
// it does not know, and its write drops them (the runs member, its whole mark, the suites' facts,
// and each run's suite, start and end).
func rewriteAsBuildBefore(t *testing.T, rig *checkStatesRig, number int, sha string) {
	t.Helper()
	key := cistore.Key(ciSettlementOwner, ciSettlementName, strconv.Itoa(number), sha)
	entry, err := rig.ci.bucket().Get(testnats.Context(t), key)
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
	if _, err := rig.ci.bucket().Update(testnats.Context(t), key, encoded, entry.Revision()); err != nil {
		t.Fatalf("write the record of #%d as the build before: %v", number, err)
	}
}

// TestTheSettlerReadsUnreadWhereTheRecordLacksASuite: #70 is open at H1, and the listener's record
// holds k3's run, a success of GitHub Actions in suite 501, with no workflow_run delivery of that
// suite. The settle publishes k3 unknown for read_failed, its detail naming suite 501, and asks for
// a whole read of H1 on #70's row. Once the delivery lands, a pull_request run, the next settle
// publishes k3 yes and clears the request. A run of acme-lint in suite 502, with no delivery, then
// changes nothing of k3, which needs no suite but 501, and a request another issue's settle left on
// the row stands, since the record no longer holds every suite of its runs; once 502's delivery
// lands, the settle clears it. It fails at main, whose settler takes the record's run of k3 and
// reads no suite.
func TestTheSettlerReadsUnreadWhereTheRecordLacksASuite(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name := ciSettlementOwner, ciSettlementName
	rig.ci.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "suite 501 has no facts", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q, want H1", asked)
	}
	if ci, _ := settlerCIOf(t, rig, 70, eachHeadH1, eachHeadH1); ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "501") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed naming suite 501", ci.State, ci.Case, ci.Detail)
	}

	rig.ci.workflowRun(owner, name, 70, eachHeadH1, 501, ciWorkflowPath, "pull_request", 7501, 1, ciAttemptStartedAt)
	rig.owe(t, rig.issue)
	wantCISuccess(t, "suite 501's delivery landed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q once the record holds every suite, want none", asked)
	}

	rig.ci.actionsRun(owner, name, 70, eachHeadH1, "acme-lint", 902, 502, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.exec(t, `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 70`, ciJobRepository)
	rig.owe(t, rig.issue)
	if events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1); len(events) != 0 {
		t.Fatalf("acme-lint's run in suite 502 moved k3: %v, want nothing", eventLines(events))
	}
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q while suite 502 has no facts, want H1, the request another settle left", asked)
	}
	rig.ci.workflowRun(owner, name, 70, eachHeadH1, 502, ".github/workflows/lint.yaml", "pull_request", 7502, 1, ciAttemptStartedAt)
	rig.owe(t, rig.issue)
	settleOwed(t, rig)
	if asked := wholeReadAsked(t, rig, 70); asked != "" {
		t.Fatalf("#70's row asks a whole read of %q once suite 502's delivery landed, want none", asked)
	}
}

// TestTheSettlerReadsUnreadWhereTheRunsAreNotWhole: #70 is open at H1, whose record the head's
// listener made with k3's run in progress; a writer of the build before then writes the record
// once, dropping its runs member and whole mark, and the head's listener writes the run's success,
// with its suite's delivery, once more. The settle publishes k3 unknown for read_failed, its detail
// saying the runs are not whole, and asks for a whole read of H1 on #70's row. Once the CI
// reconcile's whole read writes the head's runs and workflow runs (cistore.Writer.RecordHeadRuns,
// RecordWorkflowRuns), the next settle publishes k3 yes and clears the request. It fails at main,
// whose settler takes the record's run of k3 whatever its record lost.
func TestTheSettlerReadsUnreadWhereTheRunsAreNotWhole(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name := ciSettlementOwner, ciSettlementName
	rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "in_progress", "", ciRunStartedAt)
	rewriteAsBuildBefore(t, rig, 70, eachHeadH1)
	rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	if st := rig.ci.state(owner, name, 70, eachHeadH1); st.RunsWhole {
		t.Fatalf("the record of #70 is whole after the build before wrote it, want it not whole")
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "runs not whole", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	if asked := wholeReadAsked(t, rig, 70); asked != eachHeadH1 {
		t.Fatalf("#70's row asks a whole read of %q, want H1", asked)
	}
	if ci, _ := settlerCIOf(t, rig, 70, eachHeadH1, eachHeadH1); ci.Case != ciCaseReadFailed || !strings.Contains(ci.Detail, "whole") {
		t.Fatalf("k3 reads %s/%s %q, want unread for read_failed saying the runs are not whole", ci.State, ci.Case, ci.Detail)
	}

	head := contracts.CIHead{Owner: owner, Repo: name, Number: "70", SHA: eachHeadH1}
	writer := rig.ci.writer()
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

// TestTheSettlerSendsGitHubNoRequest: the settler's process holds a GitHub App key, and its GitHub
// answers every request 500 and logs it (gitHubTrap). One settle reads three open heads: #70 at
// H1, whose record lacks the facts of k3's suite; #71 at H2, whose runs a writer of the build
// before left not whole; and #72 at H3, whose record holds all the selection needs. It publishes k3
// unknown for read_failed at H1 and H2 and yes at H3, and GitHub logs no request: the settler lists
// no workflow run and reads no check run, whatever the record lacks. It fails at main, whose
// settler reads no suite.
func TestTheSettlerSendsGitHubNoRequest(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name := ciSettlementOwner, ciSettlementName
	rig.ci.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
	rig.ci.webhook(owner, name, 71, eachHeadH2, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
	rewriteAsBuildBefore(t, rig, 71, eachHeadH2)
	rig.ci.webhook(owner, name, 72, eachHeadH3, checkStatesJob, 903, "completed", "success", ciRunCompletedAt)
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
// results read decides it. Once the version in force is one whose entries do not decode, the read
// of the settle's maps fails, and the next settle publishes k3 unknown for read_failed and leaves a
// mark to read again. It fails at main, whose settler reads no map.
func TestTheSettlerReadsTheMapItsHeadsRepositoryNames(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	owner, name := ciSettlementOwner, ciSettlementName
	storeCIChecksMap(t, rig.database, ciJobRepository, ciMapCommit, nil, nil, map[string][]string{checkStatesJob: {"acme-unit / a", "acme-unit / b"}})
	rig.ci.webhook(owner, name, 70, eachHeadH1, "acme-unit / a", 901, "completed", "success", ciRunCompletedAt)
	rig.ci.webhook(owner, name, 70, eachHeadH1, "acme-unit / b", 902, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantCISuccess(t, "the mapped runs passed", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)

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
