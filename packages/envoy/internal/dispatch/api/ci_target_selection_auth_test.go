package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	reportProbeRunID      int64 = 47761148249
	reportTargetsCheckRun int64 = 146500009991
	reportRelayCheckRun   int64 = 146500009992
)

const reportRelayJobs = `  targets:
    runs-on: ubuntu-latest
    steps:
      - run: printenv
  selection-report:
    needs: targets
    runs-on: ubuntu-latest
    steps:
      - uses: ./.github/actions/dispatch-results
`

func selectionReportBody(commit, tree, comparison string) map[string]any {
	return map[string]any{
		"commit": commit, "tested_tree": tree, "base": actionsScheduleCommit,
		"comparison_head": comparison, "configuration": "ci",
		"universe": []any{map[string]any{"label": reportedTarget, "tags": []string{}}},
		"reached":  []string{}, "not_selected": []string{reportedTarget},
		"producer": map[string]any{"job": "targets", "check_run_id": reportTargetsCheckRun, "run_id": reportProbeRunID, "run_attempt": 1},
	}
}

func relayToken(t *testing.T, rig *actionsResultsRig, sender string) string {
	t.Helper()
	rig.github.workflows[actionsMergeCommit][actionsCIWorkflowPath] = actionsCIWorkflow + reportRelayJobs
	rig.github.checkRuns[reportRelayCheckRun] = specCheckRunAnswer{name: sender, headSHA: actionsPullHead}
	rig.github.reportJobs = map[int64]reportJobFixture{reportTargetsCheckRun: {runID: reportProbeRunID, attempt: 1, checkRun: reportTargetsCheckRun, name: "targets", head: actionsPullHead}}
	return rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
		claims["check_run_id"] = strconv.FormatInt(reportRelayCheckRun, 10)
	})
}

func TestASelectionSnapshotOfTheTargetsJobIsTaken(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := relayToken(t, rig, "selection-report")
	body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
	// The verified check-run lookup, not the producer's claimed job or attempt, decides provenance.
	body["producer"] = map[string]any{"job": "other", "check_run_id": reportTargetsCheckRun, "run_id": 17, "run_attempt": 2}
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
	var producer, relay, base string
	if err := rig.database.Pool.QueryRow(t.Context(), `select header->>'producer_job',header->>'job',base_sha from ci_selection_reports`).Scan(&producer, &relay, &base); err != nil {
		t.Fatal(err)
	}
	if producer != "targets" || relay != "selection-report" || base != actionsScheduleCommit {
		t.Fatalf("stored selection producer=%q relay=%q base=%q", producer, relay, base)
	}
}

// observeSelectionGitHubReads starts after setup; the producer job read proves the recorder saw
// this request's actual GitHub traffic before it checks for absent selector SHAs.
func observeSelectionGitHubReads(t *testing.T, g *specGitHub, forbidden ...string) func() {
	t.Helper()
	g.mu.Lock()
	start := len(g.requestURIs)
	g.mu.Unlock()
	return func() {
		t.Helper()
		g.mu.Lock()
		defer g.mu.Unlock()
		uris := g.requestURIs[start:]
		producerJob := "/repos/" + actionsRepository + "/actions/jobs/" + strconv.FormatInt(reportTargetsCheckRun, 10)
		sawProducer := false
		for _, uri := range uris {
			sawProducer = sawProducer || uri == producerJob
			for _, sha := range forbidden {
				if strings.Contains(uri, sha) {
					t.Errorf("selection asked GitHub about selector commit %s: %s", sha, uri)
				}
			}
		}
		if !sawProducer {
			t.Fatalf("recorder did not see the selection's required producer read %s; saw %v", producerJob, uris)
		}
	}
}

func TestSelectionReportGitHubReadCache(t *testing.T) {
	t.Parallel()
	const attempt = "/repos/" + actionsRepository + "/actions/runs/47761148249/attempts/1"
	const producer = "/repos/" + actionsRepository + "/actions/jobs/146500009991"
	for _, row := range []struct {
		name                      string
		failRead                  func(*specGitHub)
		wantAttempt, wantProducer int
	}{
		{"successes are reused", nil, 1, 1},
		{"attempt failures retry", func(g *specGitHub) { g.reportAttemptStatus = http.StatusServiceUnavailable }, 2, 0},
		{"producer failures retry", func(g *specGitHub) { g.reportJobStatus = http.StatusServiceUnavailable }, 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			token := relayToken(t, rig, "selection-report")
			if row.failRead != nil {
				row.failRead(rig.github)
			}
			var wantStored int64
			for _, configuration := range []string{"ci", "race"} {
				body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
				body["configuration"] = configuration
				response := agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token)
				if row.failRead == nil {
					assertReportStored(t, response)
					wantStored++
				} else {
					assertReportRefusal(t, response, http.StatusServiceUnavailable, "CHECK_RUN_UNREADABLE")
				}
			}
			if n := countRows(t, rig.database, `select count(*) from ci_selection_reports`); n != wantStored {
				t.Errorf("stored %d snapshots, want %d", n, wantStored)
			}
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			var attempts, producers int
			for _, uri := range rig.github.requestURIs {
				switch uri {
				case attempt:
					attempts++
				case producer:
					producers++
				}
			}
			if attempts != row.wantAttempt || producers != row.wantProducer {
				t.Errorf("GitHub reads across two posts: attempts=%d, producers=%d; want %d, %d",
					attempts, producers, row.wantAttempt, row.wantProducer)
			}
		})
	}
}

func TestStagingSelectionStoresTheSelectorBase(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	rig.github.workflows[actionsStagingCommit][actionsCIWorkflowPath] = actionsCIWorkflow + reportRelayJobs
	rig.github.checkRuns[reportRelayCheckRun] = specCheckRunAnswer{name: "selection-report", headSHA: actionsStagingCommit}
	rig.github.reportJobs = map[int64]reportJobFixture{
		reportTargetsCheckRun: {runID: reportProbeRunID, attempt: 1, checkRun: reportTargetsCheckRun, name: "targets", head: actionsStagingCommit},
	}
	token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("push", actionsStagingRef, actionsStagingCommit, reportRelayCheckRun))
	body := selectionReportBody(actionsStagingCommit, actionsStagingCommit, "")
	body["base"] = "abc123"
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token), http.StatusBadRequest, "RESULT_INPUT")
	// This SHA is arbitrary and GitHub has no fixture for it.
	const base = "7d90f3750483a76b541205d14c7d6b0beb9d43af"
	body["base"] = base
	checkGitHubReads := observeSelectionGitHubReads(t, rig.github, base)
	id := assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
	checkGitHubReads()
	var stored string
	if err := rig.database.Pool.QueryRow(t.Context(), `select base_sha from ci_selection_reports where id=$1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != base {
		t.Fatalf("stored base %q, want %q", stored, base)
	}
}

func TestAPullRequestRunsSelectionWithAComparisonHeadIsRefused(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := relayToken(t, rig, "selection-report")
	response := agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, selectionReportBody(actionsPullHead, actionsMergeCommit, actionsOtherCommit), token)
	assertReportRefusal(t, response, http.StatusBadRequest, "RESULT_INPUT")
}

func TestSelectionReportRefusesAnotherTestedTree(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := relayToken(t, rig, "selection-report")
	body := selectionReportBody(actionsPullHead, actionsOtherCommit, "")
	assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token), http.StatusForbidden, "COMMIT_NOT_THE_RUNS")
	if n := countRows(t, rig.database, `select count(*) from ci_selection_reports`); n != 0 {
		t.Fatalf("wrong tested tree stored %d snapshots", n)
	}
}

func TestMergeGroupSelectionNeedsAComparisonHead(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	rig.github.workflows[actionsQueueCommit][actionsCIWorkflowPath] = actionsCIWorkflow + reportRelayJobs
	rig.github.checkRuns[reportRelayCheckRun] = specCheckRunAnswer{name: "selection-report", headSHA: actionsQueueCommit}
	rig.github.reportJobs = map[int64]reportJobFixture{
		reportTargetsCheckRun: {runID: reportProbeRunID, attempt: 1, checkRun: reportTargetsCheckRun, name: "targets", head: actionsQueueCommit},
	}
	token := rig.actionsToken(t, actionsProbeOwnClaims, eventRun("merge_group", actionsQueueRef, actionsQueueCommit, reportRelayCheckRun))
	for _, badHead := range []string{"", "main"} {
		body := selectionReportBody(actionsQueueCommit, actionsQueueCommit, badHead)
		assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token), http.StatusBadRequest, "RESULT_INPUT")
	}
	if n := countRows(t, rig.database, `select count(*) from ci_selection_reports`); n != 0 {
		t.Fatalf("invalid comparison head stored %d snapshots", n)
	}
	body := selectionReportBody(actionsQueueCommit, actionsQueueCommit, actionsOtherCommit)
	checkGitHubReads := observeSelectionGitHubReads(t, rig.github, actionsScheduleCommit, actionsOtherCommit)
	id := assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
	checkGitHubReads()
	var stored string
	if err := rig.database.Pool.QueryRow(t.Context(), `select header->>'comparison_head' from ci_selection_reports where id=$1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != actionsOtherCommit {
		t.Fatalf("stored comparison head %q, want %q", stored, actionsOtherCommit)
	}
}

func TestSelectionReportIsAnExplicitComplement(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := relayToken(t, rig, "selection-report")
	for _, row := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"missing or incomplete complement", func(b map[string]any) { b["not_selected"] = []string{} }},
		{"missing universe", func(b map[string]any) { delete(b, "universe") }},
		{"null universe", func(b map[string]any) { b["universe"] = nil }},
		{"missing reached set", func(b map[string]any) { delete(b, "reached") }},
		{"null reached set", func(b map[string]any) { b["reached"] = nil }},
		{"missing not_selected set", func(b map[string]any) { delete(b, "not_selected") }},
		{"null not_selected set", func(b map[string]any) { b["not_selected"] = nil }},
		{"overlap", func(b map[string]any) { b["reached"] = []string{reportedTarget} }},
		{"target outside universe", func(b map[string]any) { b["not_selected"] = []string{"//example:outside"} }},
		{"duplicate universe member", func(b map[string]any) { u := b["universe"].([]any); b["universe"] = append(u, u[0]) }},
		{"missing configuration", func(b map[string]any) { delete(b, "configuration") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
			row.change(body)
			assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token), http.StatusBadRequest, "RESULT_INPUT")
		})
	}
	if stored := countRows(t, rig.database, `select count(*) from ci_selection_reports`); stored != 0 {
		t.Fatalf("invalid inventories stored %d snapshots", stored)
	}
	body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
	body["reached"], body["not_selected"] = []string{reportedTarget}, []string{}
	id := assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
	var selected bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select selected from ci_selection_rows where report_id=$1`, id).Scan(&selected); err != nil {
		t.Fatal(err)
	}
	if !selected {
		t.Fatal("a reached target held back by the run became nonselected")
	}
	body["universe"], body["reached"], body["not_selected"] = []any{}, []string{}, []string{}
	id = assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
	if rows := countRows(t, rig.database, `select count(*) from ci_selection_rows where report_id=$1`, id); rows != 0 {
		t.Fatalf("explicitly empty snapshot invented %d targets", rows)
	}
}

func TestSelectionReportRefusesAnUnverifiedRelayOrProducer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sender, code string
		status             int
		change             func(*reportJobFixture)
	}{
		{"sender is another job of ci.yaml", "go-checks", "CHECK_NOT_THIS_JOBS", 409, nil},
		{"different run", "selection-report", "CHECK_RUN_NOT_THE_RUNS", 403, func(j *reportJobFixture) { j.runID++ }},
		{"different attempt", "selection-report", "CHECK_RUN_NOT_THE_RUNS", 403, func(j *reportJobFixture) { j.attempt++ }},
		{"different head", "selection-report", "CHECK_RUN_NOT_THE_RUNS", 403, func(j *reportJobFixture) { j.head = actionsOtherCommit }},
		{"different check-run URL", "selection-report", "CHECK_RUN_NOT_THE_RUNS", 403, func(j *reportJobFixture) { j.checkRun = reportRelayCheckRun }},
		{"GitHub names another job", "selection-report", "CHECK_NOT_THIS_JOBS", 409, func(j *reportJobFixture) { j.name = "go-checks" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			token := relayToken(t, rig, row.sender)
			if row.change != nil {
				producer := rig.github.reportJobs[reportTargetsCheckRun]
				row.change(&producer)
				rig.github.reportJobs[reportTargetsCheckRun] = producer
			}
			body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
			assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token), row.status, row.code)
			if rows := countRows(t, rig.database, `select count(*) from ci_selection_reports`); rows != 0 {
				t.Fatalf("refused relay wrote %d snapshots", rows)
			}
		})
	}
}

func TestReportRoutesAcceptTheWritersShape(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	token := relayToken(t, rig, "selection-report")
	fixture := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "citarget", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var target map[string]any
	if err := json.Unmarshal(fixture("target-report.json"), &target); err != nil {
		t.Fatal(err)
	}
	target["commit"] = actionsPullHead
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, target, ownTargetToken(t, rig)))
	var snapshots []map[string]any
	if err := json.Unmarshal(fixture("selection-report.json"), &snapshots); err != nil {
		t.Fatal(err)
	}
	snapshot := snapshots[0]
	snapshot["commit"], snapshot["tested_tree"], snapshot["base"] = actionsPullHead, actionsMergeCommit, actionsScheduleCommit
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, snapshot, token))
}

func TestSelectionProducerCacheKeepsCheckRunsAndRepositoriesSeparate(t *testing.T) {
	t.Parallel()
	for _, newRepository := range []bool{false, true} {
		scope := "check run"
		if newRepository {
			scope = "repository identity"
		}
		t.Run(scope, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			token := relayToken(t, rig, "selection-report")
			body := selectionReportBody(actionsPullHead, actionsMergeCommit, "")
			assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token))
			id := reportTargetsCheckRun + 7
			wantReads := 1
			if newRepository {
				id, wantReads = reportTargetsCheckRun, 2
				newID := int64(specGitHubRepositoryID + 1)
				if _, err := rig.database.Pool.Exec(t.Context(), `update project_default_repo_ids set repo_id=$1 where project=$2`, newID, actionsProject); err != nil {
					t.Fatal(err)
				}
				token = rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
					claims["repository_id"] = strconv.FormatInt(newID, 10)
					claims["check_run_id"] = strconv.FormatInt(reportRelayCheckRun, 10)
				})
				rig.github.mu.Lock()
				rig.github.reportHeadRepositoryID = newID
				rig.github.mu.Unlock()
			}
			rig.github.mu.Lock()
			rig.github.reportJobs[id] = reportJobFixture{runID: reportProbeRunID + 1, attempt: 1, checkRun: id, name: "targets", head: actionsPullHead}
			rig.github.mu.Unlock()
			body["producer"].(map[string]any)["check_run_id"] = id
			assertReportRefusal(t, agentRequest(t, rig.handler, http.MethodPost, selectionReportPath, body, token),
				http.StatusForbidden, "CHECK_RUN_NOT_THE_RUNS")
			requireReportReadCount(t, rig.github, "/repos/"+actionsRepository+"/actions/jobs/"+strconv.FormatInt(id, 10), wantReads)
		})
	}
}

func TestPullRequestReportCacheKeepsRunsSeparate(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsPullHead), ownTargetToken(t, rig)))
	const otherRun = reportProbeRunID + 1
	const otherCheck = actionsOwnCheckRun + 7
	rig.github.mu.Lock()
	rig.github.reportOtherAttemptHeads = map[reportAttemptKey]string{{otherRun, 1}: actionsOtherCommit}
	rig.github.checkRuns[otherCheck] = specCheckRunAnswer{name: "go-checks", headSHA: actionsOtherCommit}
	rig.github.mu.Unlock()
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
		claims["run_id"] = strconv.FormatInt(otherRun, 10)
		claims["check_run_id"] = strconv.FormatInt(otherCheck, 10)
	})
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsOtherCommit), token))
	for _, id := range []int64{reportProbeRunID, otherRun} {
		requireReportReadCount(t, rig.github, "/repos/"+actionsRepository+"/actions/runs/"+strconv.FormatInt(id, 10)+"/attempts/1", 1)
	}
}

func TestPullRequestReportCacheKeepsAttemptsSeparate(t *testing.T) {
	t.Parallel()
	rig := newActionsResultsRig(t)
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsPullHead), ownTargetToken(t, rig)))
	const secondCheck = actionsOwnCheckRun + 7
	rig.github.mu.Lock()
	rig.github.reportOtherAttemptHeads = map[reportAttemptKey]string{{reportProbeRunID, 2}: actionsOtherCommit}
	rig.github.checkRuns[secondCheck] = specCheckRunAnswer{name: "go-checks", headSHA: actionsOtherCommit}
	rig.github.mu.Unlock()
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) {
		claims["run_attempt"] = "2"
		claims["check_run_id"] = strconv.FormatInt(secondCheck, 10)
	})
	assertReportStored(t, agentRequest(t, rig.handler, http.MethodPost, targetReportPath, targetReportBody(actionsOtherCommit), token))
	path := "/repos/" + actionsRepository + "/actions/runs/" + strconv.FormatInt(reportProbeRunID, 10)
	requireReportReadCount(t, rig.github, path+"/attempts/1", 1)
	requireReportReadCount(t, rig.github, path+"/attempts/2", 1)
	if n := countRows(t, rig.database, `select count(*) from ci_target_reports where run_id=$1`, reportProbeRunID); n != 2 {
		t.Fatalf("stored %d reports, want one per attempt", n)
	}
}

func requireReportReadCount(t *testing.T, github *specGitHub, uri string, want int) {
	t.Helper()
	github.mu.Lock()
	defer github.mu.Unlock()
	n := 0
	for _, request := range github.requestURIs {
		if request == uri {
			n++
		}
	}
	if n != want {
		t.Errorf("GitHub read %s %d times, want %d", uri, n, want)
	}
}
