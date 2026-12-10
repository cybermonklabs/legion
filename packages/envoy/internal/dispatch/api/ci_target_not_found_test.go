package api

import (
	"net/http"
	"testing"
)

func TestReportResourceNotFoundIsNotMissingRoute(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"ci-targets", "ci-selections"} {
		t.Run(route, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			token := rig.actionsToken(t, actionsProbeOwnClaims, workflowRefs(actionsCIWorkflowPath))
			body := completeTargetReportBody(actionsPullHead)
			if route == "ci-selections" {
				body = selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")
			}
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/UNKNOWN/"+route, body, token)
			refusal := decodeBody[refusalAnswer](t, response)
			if response.Code != http.StatusNotFound || refusal.Code != "CI_REPORT_PROJECT_NOT_FOUND" {
				t.Fatalf("registered report route's resource refusal=%d %s; it must never be router NOT_FOUND", response.Code, response.Body.String())
			}
			var targets, selections int
			if err := rig.database.Pool.QueryRow(t.Context(), `select (select count(*) from ci_target_reports),(select count(*) from ci_selection_reports)`).Scan(&targets, &selections); err != nil {
				t.Fatal(err)
			}
			if targets != 0 || selections != 0 {
				t.Fatalf("missing project stored target=%d selection=%d headers", targets, selections)
			}
		})
	}
}
