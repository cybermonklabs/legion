package api

import (
	"net/http"
	"strings"
	"testing"
)

func targetConfigurationRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, reportConfig, selectionConfig, want string
		base, plainFailure, selected              bool
	}{
		{name: "configuration exact race at head", reportConfig: "race", want: "pass"},
		{name: "configuration plain-only head does not prove race", want: "no_result"},
		{name: "configuration race pass cannot hide plain failure", reportConfig: "race", plainFailure: true, want: "fail"},
		{name: "configuration superset is not exact race", reportConfig: "race natslive", want: "no_result"},
		{name: "configuration race nonselection and race base", base: true, selectionConfig: "race", reportConfig: "race", want: "pass"},
		{name: "configuration plain base does not prove race", base: true, selectionConfig: "race", want: "no_result"},
		{name: "configuration plain nonselection cannot borrow race", base: true, reportConfig: "race", want: "no_result"},
		{name: "configuration held-back race target remains selected", base: true, selectionConfig: "race", reportConfig: "race", selected: true, want: "no_result"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := issueOfProject(t, rig.handler, actionsProject, "Exact declared configuration", ":::check{#target ci_target=\"//example:checks_test\" ci_config=\"race\" negative_control=\"Fail the configured target.\"}\nThe configured target proves this check.\n:::\n")
			writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
			post := func(commit, configuration, status string) {
				t.Helper()
				body := completeTargetReportBody(commit)
				body["configuration"] = configuration
				body["records"].([]any)[0].(map[string]any)["status"] = status
				body["summaries"].([]any)[0].(map[string]any)["status"] = status
				changes := []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}
				if commit == actionsScheduleCommit {
					changes = []func(map[string]any){scheduledRun}
				}
				response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, rig.actionsToken(t, actionsProbeOwnClaims, changes...))
				if response.Code != http.StatusCreated {
					t.Fatalf("write %q target at %s: %d %s", configuration, commit, response.Code, response.Body.String())
				}
			}
			commit := actionsPullHead
			if row.base {
				commit = actionsScheduleCommit
			}
			post(commit, row.reportConfig, "PASSED")
			if row.plainFailure {
				post(actionsPullHead, "", "FAILED")
			}
			if row.base {
				rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
				rig.github.compares["main..."+actionsScheduleCommit] = "behind"
				body := selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")
				body["configuration"] = row.selectionConfig
				if row.selected {
					body["reached"], body["not_selected"] = []string{"//example:checks_test"}, []string{}
				}
				token := targetChangesToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
				response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
				if response.Code != http.StatusCreated {
					t.Fatalf("write configuration selection: %d %s", response.Code, response.Body.String())
				}
			}
			response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
			if response.Code != http.StatusOK {
				t.Fatalf("read configured target: %d %s", response.Code, response.Body.String())
			}
			answer := decodeBody[issueCheckResults](t, response)
			if len(answer.Checks) != 1 || answer.Checks[0].CI == nil || answer.Checks[0].CI.State != row.want {
				t.Fatalf("configured result: %s, want %s", response.Body.String(), row.want)
			}
			check := answer.Checks[0]
			if check.CIConfig != "race" || !strings.Contains(check.CI.Line, actionsPullHead) {
				t.Fatalf("selector or current-head provenance lost: %s", response.Body.String())
			}
			if (check.PassStands.Answer == "yes") != (row.want == "pass") {
				t.Fatalf("configuration pass-stands disagrees: %s", response.Body.String())
			}
		})
	}
}
