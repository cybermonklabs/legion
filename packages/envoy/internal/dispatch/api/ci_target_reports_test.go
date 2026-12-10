package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

// These reports are semantic inputs, not captured runner output. The caller names
// observations only; the issuer and check-run reader supply the reporting identity.
func targetReportBody(commit string) map[string]any {
	return map[string]any{
		"commit": commit, "unit": "checks", "configuration": "ci", "invocation": "checks-1",
		"records": []any{map[string]any{
			"id":     map[string]any{"label": "//example:checks_test", "configuration": map[string]any{"id": "config"}, "run": 1, "shard": 1, "attempt": 1},
			"status": "PASSED", "execution": "executed", "tags": []string{},
			"cases": []any{map[string]any{"name": "TestChecks/nested", "status": "pass"}},
		}},
	}
}

func TestTargetReportAuthenticationAndAttribution(t *testing.T) {
	t.Parallel()
	targetCapacityRows(t)
	t.Run("anonymous target and selection reports require authentication", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		for _, report := range []struct {
			path string
			body map[string]any
		}{
			{"ci-targets", completeTargetReportBody(actionsPullHead)},
			{"ci-selections", selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")},
		} {
			response := rig.serve(brokerRequest(t, http.MethodPost, "/api/v1/projects/"+actionsProject+"/"+report.path, report.body, "", ""))
			if code, _ := refusalOf(t, response); response.Code != http.StatusUnauthorized || code != "NO_IDENTITY" {
				t.Errorf("%s anonymous report: %d %s", report.path, response.Code, response.Body.String())
			}
		}
	})
	t.Run("broker review reports retain the called job identity", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		reviewTestedOn(actionsReviewMainCommit, "behind")(rig.github)
		rig.github.runContexts = map[string]map[string]any{"7/1": {
			"id": 7, "run_attempt": 1, "event": "pull_request_review", "path": actionsReviewWorkflowPath, "head_sha": actionsReviewHead,
		}}
		token := rig.token(func(answer *ciphertoken.Introspection) {
			answer.Projects = []string{actionsProject}
			answer.CI = &ciphertoken.CIRun{
				Repository: actionsRepository, WorkflowRef: actionsRepository + "/" + actionsReviewCalledPath + "@refs/heads/main",
				Ref: "refs/pull/7753/merge", SHA: actionsReviewMerge, JobWorkflowSHA: actionsReviewMerge,
				EventName: "pull_request_review", RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted",
				CheckRunID: fmt.Sprint(actionsReviewCheckRun),
			}
		})
		response := rig.serve(rig.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", token, completeTargetReportBody(actionsReviewHead)))
		if response.Code != http.StatusCreated {
			t.Fatalf("broker review report: %d %s", response.Code, response.Body.String())
		}
		var job, headerJob string
		if err := rig.database.Pool.QueryRow(t.Context(), `select job,header->>'job' from ci_target_reports`).Scan(&job, &headerJob); err != nil {
			t.Fatal(err)
		}
		if job != "probe / probe" || headerJob != job {
			t.Fatalf("broker report retained the entry caller as job identity: job=%q header=%q", job, headerJob)
		}
	})
	for _, row := range []struct {
		name, base, commit, tree, event, job, code string
		changes                                    []func(map[string]any)
		want                                       int
		setup                                      func(*actionsResultsRig)
	}{
		{name: "A1 pull request binds the verified head", changes: []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}, commit: actionsPullHead, tree: actionsMergeCommit, event: "pull_request", job: "go-checks", want: http.StatusCreated},
		{name: "A1 caller cannot choose another head", changes: []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}, commit: actionsOtherCommit, want: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS"},
		{name: "A2 merge group keeps its own tree", changes: []func(map[string]any){queueRun}, commit: actionsQueueCommit, tree: actionsQueueCommit, event: "merge_group", job: "go-checks", want: http.StatusCreated},
		{name: "A2 merge group cannot report a member head", changes: []func(map[string]any){queueRun}, commit: actionsPullHead, want: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS"},
		{name: "A3 and A4 scheduled whole-unit run stores its actual targets and infers no selection", changes: []func(map[string]any){scheduledRun}, commit: actionsScheduleCommit, tree: actionsScheduleCommit, event: "schedule", job: "go-checks", want: http.StatusCreated},
		{name: "A5 review entry retains called job identity", base: actionsProbeReviewClaims, commit: actionsReviewHead, tree: actionsReviewMerge, event: "pull_request_review", job: "probe / probe", want: http.StatusCreated},
		{name: "A5 review entered through another workflow than large-pr-lanes.yaml", base: actionsProbeReviewClaims, changes: []func(map[string]any){func(claims map[string]any) {
			claims["workflow_ref"] = actionsRepository + "/" + actionsCIWorkflowPath + "@refs/pull/7753/merge"
		}}, commit: actionsReviewHead, want: http.StatusForbidden, code: "WORKFLOW_NOT_LARGE_PR_LANES"},
		{name: "A6 admitted reusable invocation", changes: []func(map[string]any){workflowRefs(actionsCalledWorkflowPath), func(claims map[string]any) { claims["check_run_id"] = fmt.Sprint(actionsCalledCheckRun) }}, commit: actionsPullHead, tree: actionsMergeCommit, event: "pull_request", job: "envoy-go / envoy-go", want: http.StatusCreated},
		{name: "A6 admitted docs invocation keeps its own job", changes: []func(map[string]any){workflowRefs(".github/workflows/docs-site.yaml")}, commit: actionsPullHead, tree: actionsMergeCommit, event: "pull_request", job: "docs / build-share", want: http.StatusCreated, setup: func(rig *actionsResultsRig) {
			rig.github.workflows[actionsMergeCommit][actionsCIWorkflowPath] += "  docs:\n    uses: ./.github/workflows/docs-site.yaml\n"
			rig.github.workflows[actionsMergeCommit][".github/workflows/docs-site.yaml"] = "jobs:\n  build:\n    name: build-share\n    runs-on: ubuntu-latest\n    steps:\n      - run: bazel test //docs/site:build\n"
			rig.github.checkRuns[actionsOwnCheckRun] = specCheckRunAnswer{name: "docs / build-share", headSHA: actionsPullHead}
		}},
		{name: "A8 wrong repository", changes: []func(map[string]any){func(claims map[string]any) { claims["repository"] = "example/other" }, workflowRefs(actionsCIWorkflowPath)}, commit: actionsPullHead, want: http.StatusForbidden, code: "REPOSITORY_NOT_THE_PROJECTS"},
		{name: "A8 unverified check run", changes: []func(map[string]any){workflowRefs(actionsCIWorkflowPath), func(claims map[string]any) { claims["check_run_id"] = "999" }}, commit: actionsPullHead, want: http.StatusForbidden, code: "CHECK_RUN_NOT_SHOWN"},
		{name: "ambiguous job keeps its mapping refusal", changes: []func(map[string]any){workflowRefs(actionsTwoJobsPath), func(claims map[string]any) { claims["check_run_id"] = fmt.Sprint(actionsTwoJobsCheckRun) }}, commit: actionsPullHead, want: http.StatusConflict, code: "CHECK_RUN_TWO_JOBS"},
		{name: "shared job name keeps its mapping refusal", changes: []func(map[string]any){workflowRefs(actionsSharedPath), func(claims map[string]any) { claims["check_run_id"] = fmt.Sprint(actionsSharedCheckRun) }}, commit: actionsPullHead, want: http.StatusConflict, code: "CHECK_RUN_JOB_NAME_SHARED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			if row.setup != nil {
				row.setup(rig)
			}
			base := row.base
			if base == "" {
				base = actionsProbeOwnClaims
			}
			reviewTestedOn(actionsReviewMainCommit, "behind")(rig.github)
			token := rig.actionsToken(t, base, row.changes...)
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", completeTargetReportBody(row.commit), token)
			if response.Code != row.want {
				t.Fatalf("target report status=%d body=%s, want %d", response.Code, response.Body.String(), row.want)
			}
			if row.code != "" {
				if code, _ := refusalOf(t, response); code != row.code {
					t.Fatalf("refusal code=%q, want %q: %s", code, row.code, response.Body.String())
				}
			}
			count := countRows(t, rig.database, "select count(*) from ci_target_reports")
			if row.want != http.StatusCreated {
				if count != 0 {
					t.Fatalf("refused identity left %d target headers", count)
				}
				return
			}
			if count != 1 {
				t.Fatalf("accepted report stored %d headers", count)
			}
			var encoded []byte
			var commit string
			if err := rig.database.Pool.QueryRow(t.Context(), `select header,commit_sha from ci_target_reports`).Scan(&encoded, &commit); err != nil {
				t.Fatal(err)
			}
			var header citarget.Header
			if err := json.Unmarshal(encoded, &header); err != nil {
				t.Fatal(err)
			}
			if commit != row.commit || header.Repository != actionsRepository || header.Commit != row.commit ||
				header.TestedTree != row.tree || header.EventName != row.event || header.Job != row.job || header.JobName == "" || header.RunID == 0 || header.RunAttempt != 1 || header.CheckRunID == 0 {
				t.Fatalf("verified identity lost: %s, want commit=%s tree=%s event=%s job=%s", encoded, row.commit, row.tree, row.event, row.job)
			}
			selections := countRows(t, rig.database, "select count(*) from ci_selection_reports")
			if selections != 0 {
				t.Fatalf("actual reports inferred %d nonselection snapshots", selections)
			}
			ordinary := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": actionsProject, "title": "Forbidden", "spec": "No write.\n"}, token)
			if ordinary.Code != http.StatusForbidden {
				t.Fatalf("results credential wrote an ordinary route: %d %s", ordinary.Code, ordinary.Body.String())
			}
		})
	}
	t.Run("A8 identical retry remains evidence and contradictory retry is atomic", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		body := completeTargetReportBody(actionsPullHead)
		token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
		for range 2 {
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
			if response.Code != http.StatusCreated {
				t.Fatalf("identical delivery: %d %s", response.Code, response.Body.String())
			}
		}
		body["records"].([]any)[0].(map[string]any)["status"] = "FAILED"
		valid := targetReportBody(actionsPullHead)["records"].([]any)[0].(map[string]any)
		valid["id"].(map[string]any)["label"] = "//example:other_test"
		body["records"] = append([]any{valid}, body["records"].([]any)...)
		refused := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "RESULT_CONTRADICTS" {
			t.Fatalf("contradictory retry: %d %s", refused.Code, refused.Body.String())
		}
		var headers, rows int
		if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from ci_target_reports),(select count(*) from ci_target_rows)`).Scan(&headers, &rows); err != nil {
			t.Fatal(err)
		}
		if headers != 2 || rows != 2 {
			t.Fatalf("refused retry partially stored: headers=%d rows=%d, want 2/2", headers, rows)
		}
	})
}

func TestSelectionReportIsAnExplicitComplement(t *testing.T) {
	t.Parallel()
	selectionRecordedComparisonRows(t)
	selectionAtomicComplementRows(t)
	selectionCapacityRows(t)
	rig := newActionsResultsRig(t)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	body := map[string]any{
		"commit": actionsPullHead, "base": actionsOtherCommit, "configuration": "ci", "tested_tree": actionsMergeCommit,
		"universe": []any{map[string]any{"label": "//example:checks_test", "tags": []string{}}},
		"reached":  []string{"//example:checks_test"}, "not_selected": []string{"//example:checks_test"},
		"producer": relayProducer(targetChangesCheckRun),
	}
	response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("overlapping selected and not-selected sets: status=%d body=%s, want 400", response.Code, response.Body.String())
	}
}

func selectionAtomicComplementRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"partial complement", func(body map[string]any) { body["not_selected"] = []string{} }},
		{"missing universe", func(body map[string]any) { delete(body, "universe"); body["not_selected"] = []string{} }},
		{"null universe", func(body map[string]any) { body["universe"] = nil; body["not_selected"] = []string{} }},
		{"missing reached set", func(body map[string]any) { delete(body, "reached") }},
		{"null reached set", func(body map[string]any) { body["reached"] = nil }},
		{"missing not-selected set", func(body map[string]any) {
			delete(body, "not_selected")
			body["reached"] = []string{"//example:checks_test"}
		}},
		{"null not-selected set", func(body map[string]any) {
			body["not_selected"] = nil
			body["reached"] = []string{"//example:checks_test"}
		}},
		{"nonmember reached target", func(body map[string]any) { body["reached"] = []string{"//example:not_a_member_test"} }},
		{"overlapping sets", func(body map[string]any) { body["reached"] = []string{"//example:checks_test"} }},
		{"repeated universe member", func(body map[string]any) {
			body["universe"] = append(body["universe"].([]any), body["universe"].([]any)[0])
		}},
		{"missing configuration", func(body map[string]any) { delete(body, "configuration") }},
		{"oversized universe", func(body map[string]any) {
			universe, notSelected := make([]any, citarget.MaxRecords+1), make([]string, citarget.MaxRecords+1)
			for index := range universe {
				label := fmt.Sprintf("//example:case_%d_test", index)
				universe[index], notSelected[index] = map[string]any{"label": label, "tags": []string{}}, label
			}
			body["universe"], body["not_selected"] = universe, notSelected
		}},
	} {
		t.Run("A8 atomic selection refusal "+row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
			rig.github.compares["main..."+actionsScheduleCommit] = "behind"
			token := targetRelayToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
			body := selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")
			row.change(body)
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "RESULT_INPUT" {
				t.Fatalf("invalid selection accepted: %d %s", response.Code, response.Body.String())
			}
			var headers, rows int
			if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from ci_selection_reports),(select count(*) from ci_selection_rows)`).Scan(&headers, &rows); err != nil {
				t.Fatal(err)
			}
			if headers != 0 || rows != 0 {
				t.Fatalf("refused snapshot partially stored: headers=%d rows=%d", headers, rows)
			}
			if row.name == "oversized universe" && !strings.Contains(response.Body.String(), fmt.Sprint(citarget.MaxRecords)) {
				t.Fatalf("batch refusal omits its bound: %s", response.Body.String())
			}
		})
	}
	t.Run("A7 held-back reached target remains selected", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
		rig.github.compares["main..."+actionsScheduleCommit] = "behind"
		token := targetRelayToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
		body := selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")
		body["reached"], body["not_selected"] = []string{"//example:checks_test"}, []string{}
		response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
		if response.Code != http.StatusCreated {
			t.Fatalf("held-back reached selection: %d %s", response.Code, response.Body.String())
		}
		var selected bool
		var base string
		if err := rig.database.Pool.QueryRow(t.Context(), `select r.selected,h.base_sha from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id`).Scan(&selected, &base); err != nil {
			t.Fatal(err)
		}
		if !selected || base != actionsScheduleCommit {
			t.Fatalf("held-back target lost reached/base facts: selected=%t base=%s", selected, base)
		}
	})
	t.Run("A8 explicit empty snapshot is valid", func(t *testing.T) {
		rig := newActionsResultsRig(t)
		rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
		rig.github.compares["main..."+actionsScheduleCommit] = "behind"
		token := targetRelayToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
		body := selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")
		body["universe"], body["reached"], body["not_selected"] = []any{}, []string{}, []string{}
		response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
		if response.Code != http.StatusCreated {
			t.Fatalf("explicit empty snapshot: %d %s", response.Code, response.Body.String())
		}
		var headers, rows int
		if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from ci_selection_reports),(select count(*) from ci_selection_rows)`).Scan(&headers, &rows); err != nil {
			t.Fatal(err)
		}
		if headers != 1 || rows != 0 {
			t.Fatalf("empty snapshot invented target evidence: headers=%d rows=%d", headers, rows)
		}
	})
}
