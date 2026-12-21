package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	targetReportPath        = "/api/v2/projects/" + actionsProject + "/ci-targets"
	selectionReportPath     = "/api/v2/projects/" + actionsProject + "/ci-selections"
	reportedTarget          = "//example:checks_test"
	unreportedStagingTarget = "//example:unreported_test"
)

func targetReportBody(commit string) map[string]any {
	return map[string]any{
		"commit": commit, "unit": "checks", "configuration": "ci", "invocation": "checks-1",
		"records": []any{map[string]any{
			"id":     map[string]any{"label": reportedTarget, "configuration": map[string]any{"id": "config"}, "run": 1, "shard": 1, "attempt": 1},
			"status": "PASSED", "execution": "executed", "tags": []string{},
			"cases": []any{map[string]any{"name": "TestChecks/nested", "status": "pass"}},
		}},
		"summaries": []any{map[string]any{"label": reportedTarget, "configuration": "config", "status": "PASSED", "runs": 1, "shards": 1, "total": 1}},
	}
}

func ownTargetToken(t *testing.T, rig *actionsResultsRig) string {
	t.Helper()
	return rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
}

func assertReportRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if got := decodeBody[refusalAnswer](t, response); response.Code != status || got.Code != code {
		t.Fatalf("report response: %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
}

func assertReportStored(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("report response: %d %s, want 201", response.Code, response.Body.String())
	}
	got := decodeBody[struct {
		ID string `json:"id"`
	}](t, response)
	if got.ID == "" {
		t.Fatalf("missing stored report id: %s", response.Body.String())
	}
	return got.ID
}

func TestTargetReportAuthenticationAndAttribution(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	for _, row := range []struct {
		path string
		body any
	}{
		{targetReportPath, targetReportBody(actionsPullHead)},
		{selectionReportPath, selectionReportBody(actionsPullHead, actionsMergeCommit, "")},
	} {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, brokerRequest(t, http.MethodPost, row.path, row.body, "", ""))
		assertReportRefusal(t, response, http.StatusUnauthorized, "NO_IDENTITY")
		assertReportRefusal(t, rig.asPerson(t, http.MethodPost, row.path, row.body), http.StatusForbidden, "RESULTS_SCOPE_REQUIRED")
	}
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsPullHead), ownTargetToken(t, rig)))
	var encoded []byte
	if err := rig.database.Pool.QueryRow(t.Context(), `select header from ci_target_reports`).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	var header citarget.Header
	if err := json.Unmarshal(encoded, &header); err != nil {
		t.Fatal(err)
	}
	if header.Repository != actionsRepository || header.Commit != actionsPullHead || header.TestedTree != actionsMergeCommit || header.Job != "go-checks" || header.CheckRunID != actionsOwnCheckRun || header.RunAttempt != 1 || header.RunID == 0 {
		t.Fatalf("report does not retain the verified job and run: %s", encoded)
	}
}

func TestCIReportsRefuseAnUndeclaredIdentityField(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := relayToken(t, rig, "selection-report")
	for _, row := range []struct {
		path, message string
		body          map[string]any
	}{
		{targetReportPath, "target reports take observations only, not caller-selected identity", targetReportBody(actionsPullHead)},
		{selectionReportPath, "selection reports take observations only, not caller-selected identity", selectionReportBody(actionsPullHead, actionsMergeCommit, "")},
	} {
		row.body["run_id"] = 1
		response := agentRequest(t, rig.handler, http.MethodPost, row.path, row.body, token)
		assertReportRefusal(t, response, http.StatusBadRequest, "RESULT_INPUT")
		if !strings.Contains(response.Body.String(), row.message) {
			t.Fatalf("report %s: %s", row.path, response.Body.String())
		}
	}
}

func TestReportResourceNotFoundIsNotMissingRoute(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := ownTargetToken(t, rig)
	for _, row := range []struct {
		suffix string
		body   any
	}{
		{"ci-targets", targetReportBody(actionsPullHead)},
		{"ci-selections", selectionReportBody(actionsPullHead, actionsMergeCommit, "")},
	} {
		assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v2/projects/UNKNOWN/"+row.suffix, row.body, token), http.StatusNotFound, "PROJECT_NOT_FOUND")
	}
}

func TestAPushRunOnTheMergeBotsBranchIsAdmitted(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	const commit = "8086481cc79380029ef5fc9c399356917316a22e"
	const ref = "refs/heads/automation/merge-bot/01a2947c-92a9-76eb-bc9f-ad65d6c9baaf/1"
	rig.github.workflows[commit] = map[string]string{actionsCIWorkflowPath: actionsCIWorkflow}
	rig.github.checkRuns[actionsStagingCheckRun] = specCheckRunAnswer{name: "go-checks", headSHA: commit}
	token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("push", ref, commit, actionsStagingCheckRun))
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(commit), token))
	var stored string
	if err := rig.database.Pool.QueryRow(t.Context(), `select commit_sha from ci_target_reports`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != commit {
		t.Fatalf("push report stored at %q, want %q", stored, commit)
	}
}

func storeStagingReportPair(t *testing.T, members []citarget.GroupMember) *actionsResultsRig {
	t.Helper()
	rig := newActionsResultsRig(t)
	commit := actionsStagingCommit
	rig.github.workflows[commit][actionsCIWorkflowPath] = actionsCIWorkflow + reportRelayJobs
	rig.github.checkRuns[actionsStagingCheckRun] = specCheckRunAnswer{name: "go-checks", headSHA: commit}
	rig.github.checkRuns[reportRelayCheckRun] = specCheckRunAnswer{name: "selection-report", headSHA: commit}
	rig.github.reportJobs = map[int64]reportJobFixture{
		reportTargetsCheckRun: {runID: reportProbeRunID, attempt: 1, checkRun: reportTargetsCheckRun, name: "targets", head: commit},
	}
	report := targetReportBody(commit)
	selection := selectionReportBody(commit, commit, "")
	selection["universe"] = append(selection["universe"].([]any),
		map[string]any{"label": unreportedStagingTarget, "tags": []string{}})
	selection["reached"], selection["not_selected"] = []string{reportedTarget, unreportedStagingTarget}, []string{}
	if len(members) != 0 {
		report["members"] = members
		selection["members"] = members
	}
	for _, row := range []struct {
		path string
		body map[string]any
		job  int64
	}{
		{targetReportPath, report, actionsStagingCheckRun},
		{selectionReportPath, selection, reportRelayCheckRun},
	} {
		token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("push", actionsStagingRef, commit, row.job))
		assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, row.path, row.body, token))
	}
	return rig
}

func TestStagingReportRoutesKeepMembersForTheVerifiedRun(t *testing.T) {
	t.Parallel()
	members := []citarget.GroupMember{{Number: 30, Head: actionsPullHead}, {Number: 12, Head: strings.Repeat("c", 64)}}
	rig := storeStagingReportPair(t, members)
	commit := actionsStagingCommit
	response := rig.asPerson(t, http.MethodGet, targetReportPath+"?"+url.Values{"commit": {commit}, "target": {reportedTarget}}.Encode(), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read staging reports: %d %s", response.Code, response.Body.String())
	}
	listed := decodeBody[ciTargetReports](t, response).Reports
	if len(listed) != 1 || !slices.Equal(listed[0].Members, members) {
		t.Fatalf("stored target report lost its member list: %s", response.Body.String())
	}
	run := cireports.GroupRun{Repository: actionsRepository, Commit: commit, ID: reportProbeRunID, Attempt: 1}
	for _, member := range members {
		evidence, _, err := cireports.GroupEvidenceAt(t.Context(), rig.database.Pool, run, member, reportedTarget)
		if err != nil || len(evidence.Reports) != 1 || !slices.Equal(evidence.Reports[0].Members, members) ||
			len(evidence.Selections) != 1 || !slices.Equal(evidence.Selections[0].Members, members) {
			t.Fatalf("member %+v: evidence %+v, error %v; want one report and selection with members %+v", member, evidence, err, members)
		}
		reached, found, err := cireports.GroupReachedTargets(t.Context(), rig.database.Pool, run, member)
		if err != nil || !found || len(reached) != 2 || !slices.Contains(reached, reportedTarget) || !slices.Contains(reached, unreportedStagingTarget) {
			t.Fatalf("member %+v reached %v (found=%t, error=%v), want both the reported and unreported targets", member, reached, found, err)
		}
		missing, _, err := cireports.GroupEvidenceAt(t.Context(), rig.database.Pool, run, member, unreportedStagingTarget)
		if err != nil || len(missing.Reports) != 0 || len(missing.Selections) != 1 {
			t.Fatalf("member %+v read unreported evidence %+v (%v), want selection without a target report", member, missing, err)
		}
		answer := citarget.DeriveAt(missing, commit, citarget.Selector{Target: unreportedStagingTarget})
		if answer.State != citarget.StateNoResult {
			t.Fatalf("member %+v unreported reached target = %+v, want no result, not not_selected", member, answer)
		}
	}
}

func TestPreviousProducerReportsDoNotProveStagingMembers(t *testing.T) {
	t.Parallel()
	rig := storeStagingReportPair(t, nil)
	run := cireports.GroupRun{Repository: actionsRepository, Commit: actionsStagingCommit, ID: reportProbeRunID, Attempt: 1}
	member := citarget.GroupMember{Number: 30, Head: actionsPullHead}
	evidence, _, err := cireports.GroupEvidenceAt(t.Context(), rig.database.Pool, run, member, reportedTarget)
	if err != nil || len(evidence.Reports) != 0 || len(evidence.Selections) != 0 {
		t.Fatalf("previous producer proved member %+v: evidence %+v, error %v", member, evidence, err)
	}
	reached, found, err := cireports.GroupReachedTargets(t.Context(), rig.database.Pool, run, member)
	if err != nil || found || len(reached) != 0 {
		t.Fatalf("previous producer's reached set = %v, found %t, error %v; want no member selection", reached, found, err)
	}
}

func TestOrdinaryReportCannotNameStagingMembers(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	relay := relayToken(t, rig, "selection-report")
	members := []citarget.GroupMember{{Number: 30, Head: actionsPullHead}}
	report := targetReportBody(actionsPullHead)
	report["members"] = members
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, report, ownTargetToken(t, rig)), http.StatusBadRequest, "RESULT_INPUT")
	selection := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
	selection["members"] = members
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, selection, relay), http.StatusBadRequest, "RESULT_INPUT")
}

func TestAPushRunOfAnotherBranchIsRefused(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("push", "refs/heads/feature", actionsStagingCommit, actionsStagingCheckRun))
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsStagingCommit), token), http.StatusForbidden, "RUN_EVENT_REFUSED")
	if stored := countRows(t, rig.database, `select count(*) from ci_target_reports`); stored != 0 {
		t.Fatalf("refused push stored %d reports", stored)
	}
}

func TestTheStoredReportsOfATargetAtACommitAreRead(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := ownTargetToken(t, rig)
	read := func(commit, target string) *httptest.ResponseRecorder {
		return rig.asPerson(t, http.MethodGet, targetReportPath+"?"+url.Values{"commit": {commit}, "target": {target}}.Encode(), nil)
	}
	type listedReport struct {
		RunID         int64              `json:"run_id"`
		RunAttempt    int                `json:"run_attempt"`
		CheckRunID    int64              `json:"check_run_id"`
		Job           string             `json:"job"`
		Unit          string             `json:"unit"`
		Configuration string             `json:"bazel_configuration"`
		RecordedAt    string             `json:"recorded_at"`
		Records       []citarget.Record  `json:"records"`
		Summaries     []citarget.Summary `json:"summaries"`
	}
	body := targetReportBody(actionsPullHead)
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token))
	body["unit"], body["invocation"] = "checks-2", "checks-2"
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token))
	response := read(actionsPullHead, reportedTarget)
	if response.Code != http.StatusOK {
		t.Fatalf("read reports: %d %s", response.Code, response.Body.String())
	}
	got := decodeBody[struct {
		Reports []listedReport `json:"reports"`
	}](t, response).Reports
	if len(got) != 2 || got[0].Unit != "checks-2" || got[1].Unit != "checks" || got[0].RunID == 0 || got[0].RunAttempt != 1 || got[0].CheckRunID != actionsOwnCheckRun || got[0].Job != "go-checks" || got[0].Configuration != "" || got[0].RecordedAt == "" || len(got[0].Records) != 1 || got[0].Records[0].ID.Label != reportedTarget || len(got[0].Summaries) != 1 || got[0].Summaries[0].Label != reportedTarget {
		t.Fatalf("stored report list lost provenance, target observations or newest-first order: %s", response.Body.String())
	}
	for _, query := range [][2]string{{actionsPullHead, "//example:unseen_test"}, {actionsOtherCommit, reportedTarget}} {
		absent := read(query[0], query[1])
		if absent.Code != http.StatusOK || strings.TrimSpace(absent.Body.String()) != `{"reports":[]}` {
			t.Fatalf("nonmatching report read: %d %s", absent.Code, absent.Body.String())
		}
	}
	assertReportRefusal(t, read("deadbeef", reportedTarget), http.StatusBadRequest, "RESULT_INPUT")
	assertReportRefusal(t, read(actionsPullHead, ""), http.StatusBadRequest, "RESULT_INPUT")
}

func TestTheTargetReportReadKeepsTheNewestSixtyFourRows(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	written := assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath,
		targetReportBody(actionsPullHead), ownTargetToken(t, rig)))
	// Seed one row past the write bound directly so the route's read bound must act on its own.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with extra as (
			insert into ci_target_reports (project_key,repository,commit_sha,job,unit,bazel_configuration,run_id,run_attempt,check_run_id,invocation,header,recorded_at)
			select h.project_key,h.repository,h.commit_sha,h.job,'extra-'||n,h.bazel_configuration,h.run_id,
				h.run_attempt,h.check_run_id,'extra-'||n,h.header,h.recorded_at + n * interval '1 second'
			from ci_target_reports h cross join generate_series(1,64) n where h.id=$1
			returning id
		)
		insert into ci_target_rows (report_id,target,records,summaries)
		select e.id,r.target,r.records,r.summaries from extra e cross join ci_target_rows r where r.report_id=$1`, written); err != nil {
		t.Fatal(err)
	}
	response := rig.asPerson(t, http.MethodGet, targetReportPath+"?"+url.Values{
		"commit": {actionsPullHead}, "target": {reportedTarget},
	}.Encode(), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read reports: %d %s", response.Code, response.Body.String())
	}
	got := decodeBody[struct {
		Reports []struct{ Unit string } `json:"reports"`
	}](t, response).Reports
	if len(got) != 64 {
		t.Fatalf("read %d reports, want 64", len(got))
	}
	for i, report := range got {
		if want := fmt.Sprintf("extra-%d", 64-i); report.Unit != want {
			t.Fatalf("report %d has unit %q, want %q", i, report.Unit, want)
		}
	}
}

func TestTargetReportRefusesContradictingObservations(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := ownTargetToken(t, rig)
	body := targetReportBody(actionsPullHead)
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token))
	body["records"].([]any)[0].(map[string]any)["execution"] = "reused-local"
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token),
		http.StatusBadRequest, "RESULT_CONTRADICTS")
	if n := countRows(t, rig.database, `select count(*) from ci_target_rows`); n != 1 {
		t.Fatalf("contradiction changed the number of stored rows to %d", n)
	}
}

func TestTargetReportRefusesTheSixtyFifthRow(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := ownTargetToken(t, rig)
	body := targetReportBody(actionsPullHead)
	for i := range 64 {
		body["invocation"] = fmt.Sprintf("checks-%d", i+1)
		assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token))
	}
	body["invocation"] = "checks-65"
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token), http.StatusBadRequest, "CAP_EXCEEDED")
	if stored := countRows(t, rig.database, `select count(*) from ci_target_rows`); stored != 64 {
		t.Fatalf("stored %d target rows, want 64", stored)
	}
}

func TestAForkPullRequestRunsReportIsRefused(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	rig.github.reportHeadRepositoryID = specGitHubRepositoryID + 1
	response := agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsPullHead), ownTargetToken(t, rig))
	assertReportRefusal(t, response, http.StatusForbidden, "REPOSITORY_NOT_THE_PROJECTS")
	if stored := countRows(t, rig.database, `select count(*) from ci_target_reports`); stored != 0 {
		t.Fatalf("fork report wrote %d target headers", stored)
	}
}

func TestPullRequestReportRefusesAnAttemptAtAnotherHead(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	rig.github.reportAttemptHead = actionsOtherCommit
	response := agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsPullHead), ownTargetToken(t, rig))
	assertReportRefusal(t, response, http.StatusForbidden, "CHECK_RUN_NOT_THE_RUNS")
	if stored := countRows(t, rig.database, `select count(*) from ci_target_reports`); stored != 0 {
		t.Fatalf("report of another attempt head wrote %d target headers", stored)
	}
}

func TestUnadmittedProducerCannotProduceATargetPass(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	rig := newActionsResultsRig(t)
	issue := issueOfProject(t, rig.handler, actionsProject, "An unadmitted producer proves nothing", reportCheckDocument)
	writeHead(t, rig.database, actionsRepository, 1, actionsStagingCommit, "open", issue)
	token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("workflow_dispatch", "refs/heads/feature", actionsStagingCommit, actionsStagingCheckRun))
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsStagingCommit), token), http.StatusForbidden, "RUN_EVENT_REFUSED")
	got := checkOf(t, readResults(t, rig.handler, issue), "target")
	if got.CI == nil || got.CI.State != "no_result" || got.PassStands.Answer == "yes" {
		t.Fatalf("unadmitted run produced target evidence: %+v", got)
	}
}

const reportCheckDocument = ":::check{#target ci_target=\"//example:checks_test\" negative_control=\"Fail the target.\"}\nThe target proves this check.\n:::\n"

func TestAPostedReportMovesTheCheckStateAtItsHead(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	rig := newActionsResultsRig(t)
	issue := issueOfProject(t, rig.handler, actionsProject, "A report moves the target's check state", reportCheckDocument)
	writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
	callers, err := rig.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatal(err)
	}
	settler := newCheckStatesSettler(rig.deps, leases, checkStatesTestSchedule, checkStatesHooks{})
	settleOwedBy(t, rig.database, settler)
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsPullHead), ownTargetToken(t, rig)))
	settleOwedBy(t, rig.database, settler)
	var verdict, reason, ciCase string
	if err := rig.database.Pool.QueryRow(t.Context(), `select state,reason,ci_case from check_states where issue_key=$1 and head_sha=$2`, issue, actionsPullHead).Scan(&verdict, &reason, &ciCase); err != nil {
		t.Fatal(err)
	}
	if verdict != "yes" || reason != "" || ciCase != "target_pass" {
		t.Fatalf("settled state (%s, %s, %s), want (yes, empty, target_pass)", verdict, reason, ciCase)
	}
}

func TestAPostedSelectionMovesTheCheckStateAtItsHead(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	rig := newActionsResultsRig(t)
	issue := issueOfProject(t, rig.handler, actionsProject, "A selection moves the target's check state", reportCheckDocument)
	writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
	callers, err := rig.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatal(err)
	}
	settler := newCheckStatesSettler(rig.deps, leases, checkStatesTestSchedule, checkStatesHooks{})
	wantState := func(wantVerdict, wantReason, wantCase string) {
		t.Helper()
		var verdict, reason, ciCase string
		if err := rig.database.Pool.QueryRow(t.Context(), `select state,reason,ci_case from check_states where issue_key=$1 and head_sha=$2`, issue, actionsPullHead).Scan(&verdict, &reason, &ciCase); err != nil {
			t.Fatal(err)
		}
		if verdict != wantVerdict || reason != wantReason || ciCase != wantCase {
			t.Fatalf("settled state (%q, %q, %q), want (%q, %q, %q)", verdict, reason, ciCase, wantVerdict, wantReason, wantCase)
		}
	}
	settleOwedBy(t, rig.database, settler)
	wantState("no", "no_result", "target_no_result")
	token := relayToken(t, rig, "selection-report")
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath,
		selectionReportBody(actionsPullHead, actionsMergeCommit, ""), token))
	settleOwedBy(t, rig.database, settler)
	wantState("yes", "", "target_not_selected")
}

func TestTargetReportReadKeepsProjectsSeparate(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := ownTargetToken(t, rig)
	otherPath := "/api/v2/projects/OTHER/ci-targets"
	if set := rig.asPerson(t, http.MethodPut, "/api/v1/projects/OTHER/default-repository", map[string]any{"repo": actionsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set OTHER's repository: %d %s", set.Code, set.Body.String())
	}
	query := url.Values{"commit": {actionsPullHead}, "target": {reportedTarget}}.Encode()
	body := targetReportBody(actionsPullHead)
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, body, token))
	readUnits := func(path string) []string {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, path+"?"+query, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", path, response.Code, response.Body.String())
		}
		report := decodeBody[struct {
			Reports []struct{ Unit string } `json:"reports"`
		}](t, response)
		units := make([]string, 0, len(report.Reports))
		for _, row := range report.Reports {
			units = append(units, row.Unit)
		}
		return units
	}
	if own := readUnits(targetReportPath); len(own) != 1 || own[0] != "checks" {
		t.Fatalf("the reporting project's own read returned %v, want [checks]", own)
	}
	if other := readUnits(otherPath); len(other) != 0 {
		t.Fatalf("OTHER read the report CI stored under %s: %v", actionsProject, other)
	}
	body["unit"] = "other-checks"
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, otherPath, body, token))
	if own := readUnits(targetReportPath); len(own) != 1 || own[0] != "checks" {
		t.Fatalf("%s read the other project's report: %v", actionsProject, own)
	}
	if other := readUnits(otherPath); len(other) != 1 || other[0] != "other-checks" {
		t.Fatalf("OTHER read %v, want [other-checks]", other)
	}
}

func TestCIReportRefusesContradictoryGitHubIdentityPermanently(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code string
		status     int
		change     func(*specGitHub)
	}{
		{"wrong_event", "RUN_EVENT_REFUSED", 403, func(g *specGitHub) { g.reportAttemptEvent = "push" }},
		{"wrong_workflow", "WORKFLOW_NOT_CI", 403, func(g *specGitHub) { g.reportAttemptWorkflow = ".github/workflows/other.yaml" }},
		{"invalid_head_repository", "REPOSITORY_NOT_THE_PROJECTS", 403, func(g *specGitHub) { g.reportHeadRepositoryID = -1 }},
		{"wrong_run_id", "CHECK_RUN_NOT_THE_RUNS", 403, func(g *specGitHub) { g.reportAttemptID = reportProbeRunID + 1 }},
		{"invalid_head_commit", "CHECK_RUN_NOT_THE_RUNS", 403, func(g *specGitHub) { g.reportAttemptHead = "deadbeef" }},
		{"wrong_job_id", "CHECK_RUN_NOT_THE_RUNS", 403, func(g *specGitHub) { g.reportJobID = reportTargetsCheckRun + 1 }},
		{"github_did_not_answer", "CHECK_RUN_UNREADABLE", 503, func(g *specGitHub) { g.reportAttemptStatus = 503 }},
		{"github_cannot_show_attempt", "CHECK_RUN_NOT_SHOWN", 403, func(g *specGitHub) { g.reportAttemptStatus = 404 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			token := relayToken(t, rig, "selection-report")
			row.change(rig.github)
			body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
			assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token), row.status, row.code)
			if n := countRows(t, rig.database, `select count(*) from ci_selection_reports`); n != 0 {
				t.Fatalf("stored %d snapshots with an unverified identity", n)
			}
		})
	}
}

func TestCIReportRoutesAcceptSHA256Commits(t *testing.T) {
	t.Parallel()
	head, tested, base, comparison := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	t.Run("target write", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		rig.github.workflows[tested] = map[string]string{actionsCIWorkflowPath: actionsCIWorkflow}
		rig.github.checkRuns[actionsOwnCheckRun] = specCheckRunAnswer{name: "go-checks", headSHA: head}
		rig.github.reportAttemptHead = head
		token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
			claims["sha"], claims["workflow_sha"], claims["job_workflow_sha"] = tested, tested, tested
		})
		id := assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(head), token))
		var storedHead, storedTree string
		if err := rig.database.Pool.QueryRow(t.Context(), `select commit_sha,header->>'tested_tree' from ci_target_reports where id=$1`, id).Scan(&storedHead, &storedTree); err != nil {
			t.Fatal(err)
		}
		if storedHead != head || storedTree != tested {
			t.Fatalf("stored head and tested tree: %q %q, want %q %q", storedHead, storedTree, head, tested)
		}
	})
	writeSelection := func(t *testing.T, event, ref string) {
		t.Helper()
		rig := newActionsResultsRig(t)
		rig.github.workflows[head] = map[string]string{actionsCIWorkflowPath: actionsCIWorkflow + reportRelayJobs}
		rig.github.checkRuns[reportRelayCheckRun] = specCheckRunAnswer{name: "selection-report", headSHA: head}
		rig.github.reportJobs = map[int64]reportJobFixture{reportTargetsCheckRun: {
			runID: reportProbeRunID, attempt: 1, checkRun: reportTargetsCheckRun, name: "targets", head: head,
		}}
		token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun(event, ref, head, reportRelayCheckRun))
		body := selectionReportBody(head, head, comparison)
		body["base"] = base
		id := assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
		var storedHead, storedTree, storedBase, storedComparison string
		if err := rig.database.Pool.QueryRow(t.Context(), `select commit_sha,header->>'tested_tree',base_sha,header->>'comparison_head' from ci_selection_reports where id=$1`, id).
			Scan(&storedHead, &storedTree, &storedBase, &storedComparison); err != nil {
			t.Fatal(err)
		}
		if storedHead != head || storedTree != head || storedBase != base || storedComparison != comparison {
			t.Fatalf("stored SHA-256 selection: head=%q tree=%q base=%q comparison=%q", storedHead, storedTree, storedBase, storedComparison)
		}
	}
	t.Run("selection write", func(t *testing.T) {
		writeSelection(t, "merge_group", actionsQueueRef)
	})
	t.Run("scheduled selection with comparison head", func(t *testing.T) {
		writeSelection(t, "schedule", "refs/heads/main")
	})
	t.Run("target read", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		rig.github.workflows[head] = map[string]string{actionsCIWorkflowPath: actionsCIWorkflow}
		rig.github.checkRuns[actionsScheduleCheckRun] = specCheckRunAnswer{name: "go-checks", headSHA: head}
		token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("schedule", "refs/heads/main", head, actionsScheduleCheckRun))
		assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(head), token))
		query := url.Values{"commit": {head}, "target": {reportedTarget}}
		res := rig.asPerson(t, http.MethodGet, targetReportPath+"?"+query.Encode(), nil)
		if res.Code != http.StatusOK {
			t.Fatalf("read SHA-256 report: %d %s", res.Code, res.Body.String())
		}
		answer := decodeBody[struct {
			Reports []struct {
				CheckRunID int64 `json:"check_run_id"`
			} `json:"reports"`
		}](t, res)
		if len(answer.Reports) != 1 || answer.Reports[0].CheckRunID != actionsScheduleCheckRun {
			t.Fatalf("read SHA-256 report: %s", res.Body.String())
		}
	})
}
