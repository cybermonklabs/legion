package api

import (
	"net/http"
	"testing"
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
	for _, row := range []struct {
		name    string
		changes []func(map[string]any)
		commit  string
		want    int
	}{
		{name: "A1 pull request binds the verified head", changes: []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}, commit: actionsPullHead, want: http.StatusCreated},
		{name: "A1 caller cannot choose another head", changes: []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}, commit: actionsOtherCommit, want: http.StatusForbidden},
		{name: "A2 merge group keeps its own tree", changes: []func(map[string]any){queueRun}, commit: actionsQueueCommit, want: http.StatusCreated},
		{name: "A3 scheduled target can pass", changes: []func(map[string]any){scheduledRun}, commit: actionsScheduleCommit, want: http.StatusCreated},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			token := rig.actionsToken(t, actionsProbeOwnClaims, row.changes...)
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", targetReportBody(row.commit), token)
			if response.Code != row.want {
				t.Fatalf("target report status=%d body=%s, want %d", response.Code, response.Body.String(), row.want)
			}
		})
	}
}

func TestSelectionReportIsAnExplicitComplement(t *testing.T) {
	t.Parallel()
	selectionRecordedComparisonRows(t)
	rig := newActionsResultsRig(t)
	token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
	body := map[string]any{
		"commit": actionsPullHead, "base": actionsOtherCommit, "configuration": "ci", "tested_tree": actionsMergeCommit,
		"universe": []any{map[string]any{"label": "//example:checks_test", "tags": []string{}}},
		"reached":  []string{"//example:checks_test"}, "not_selected": []string{"//example:checks_test"},
	}
	response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("overlapping selected and not-selected sets: status=%d body=%s, want 400", response.Code, response.Body.String())
	}
}
