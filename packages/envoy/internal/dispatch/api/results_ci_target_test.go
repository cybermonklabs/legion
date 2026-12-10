package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestBazelTargetResultsAtHead(t *testing.T) {
	// Not parallel: this next-release proof enables staged document creation.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	targetConfigurationRows(t)
	for _, row := range []struct {
		name, status, execution, test, want string
		external, base, selected, noReport  bool
	}{
		{name: "D1 executed", status: "PASSED", execution: "executed", want: "pass"},
		{name: "D2 local reuse", status: "PASSED", execution: "reused-local", want: "pass"},
		{name: "D3 remote reuse", status: "PASSED", execution: "reused-remote", want: "pass"},
		{name: "D4 explicit base", status: "PASSED", execution: "executed", base: true, want: "pass"},
		{name: "D5 missing base", base: true, noReport: true, want: "no_result"},
		{name: "D6 selected without report", base: true, selected: true, status: "PASSED", execution: "executed", want: "no_result"},
		{name: "D7 target failed beside passing case", status: "FAILED", execution: "executed", test: "TestChecks/nested", want: "fail"},
		{name: "D8 skipped target", status: "SKIPPED", execution: "executed", want: "no_result"},
		{name: "D9 missing named case", status: "PASSED", execution: "executed", test: "TestAbsent", want: "no_result"},
		{name: "D10 external local reuse", status: "PASSED", execution: "reused-local", external: true, want: "no_result"},
		{name: "D10 external remote reuse", status: "PASSED", execution: "reused-remote", external: true, want: "no_result"},
		{name: "D10 external base execution", status: "PASSED", execution: "executed", external: true, base: true, want: "pass"},
		{name: "D12 exact nested case", status: "PASSED", execution: "executed", test: "TestChecks/nested", want: "pass"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			attributes := `ci_target="//example:checks_test" negative_control="Make the target fail."`
			if row.test != "" {
				attributes += ` ci_test="` + row.test + `"`
			}
			issue := issueOfProject(t, rig.handler, actionsProject, "Bazel target result", ":::check{#target "+attributes+"}\nThe target proves this check.\n:::\n")
			writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
			if !row.noReport {
				commit := actionsPullHead
				changes := []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}
				if row.base {
					commit = actionsScheduleCommit
					changes = []func(map[string]any){scheduledRun}
				}
				body := targetReportBody(commit)
				record := body["records"].([]any)[0].(map[string]any)
				record["status"], record["execution"] = row.status, row.execution
				if row.external {
					record["tags"] = []string{"external"}
				}
				body["summaries"] = []any{map[string]any{"label": "//example:checks_test", "configuration": "config", "status": row.status, "runs": 1, "shards": 1, "total": 1}}
				token := rig.actionsToken(t, actionsProbeOwnClaims, changes...)
				written := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, token)
				if written.Code != http.StatusCreated {
					t.Fatalf("write target report: %d %s", written.Code, written.Body.String())
				}
			}
			if row.base {
				rig.github.compares["main..."+actionsScheduleCommit] = "behind"
				rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
				tags := []string{}
				if row.external {
					tags = []string{"external"}
				}
				reached, notSelected := []string{}, []string{"//example:checks_test"}
				if row.selected {
					reached, notSelected = notSelected, reached
				}
				body := map[string]any{"commit": actionsPullHead, "tested_tree": actionsMergeCommit, "base": actionsScheduleCommit, "configuration": "ci", "universe": []any{map[string]any{"label": "//example:checks_test", "tags": tags}}, "reached": reached, "not_selected": notSelected}
				token := targetChangesToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
				written := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
				if written.Code != http.StatusCreated {
					t.Fatalf("write selection report: %d %s", written.Code, written.Body.String())
				}
			}
			response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
			if response.Code != http.StatusOK {
				t.Fatalf("read target results: %d %s", response.Code, response.Body.String())
			}
			answer := decodeBody[issueCheckResults](t, response)
			if len(answer.Checks) != 1 || answer.Checks[0].CI == nil {
				t.Fatalf("missing target read: %s", response.Body.String())
			}
			check := answer.Checks[0]
			if check.CI.State != row.want || check.CI.Commit != actionsPullHead {
				t.Fatalf("head result=%+v, want %s at %s", check.CI, row.want, actionsPullHead)
			}
			if !strings.Contains(check.CI.Line, actionsPullHead) {
				t.Fatalf("copyable line omits its head: %s", check.CI.Line)
			}
			if row.base && row.want == "pass" && (check.CI.SelectionBase != actionsScheduleCommit || check.CI.SourceCommit != actionsScheduleCommit) {
				t.Fatalf("base pass lost provenance: %+v", check.CI)
			}
			if row.want == "pass" && check.PassStands.Answer != "yes" {
				t.Fatalf("target pass does not stand: %+v", check.PassStands)
			}
			if row.want != "pass" && check.PassStands.Answer == "yes" {
				t.Fatalf("no target pass but pass stands: %+v", check.PassStands)
			}
		})
	}
}
