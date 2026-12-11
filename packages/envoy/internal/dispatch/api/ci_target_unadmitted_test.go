package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func completeTargetReportBody(commit string) map[string]any {
	body := targetReportBody(commit)
	body["summaries"] = []any{map[string]any{"label": "//example:checks_test", "configuration": "config", "status": "PASSED", "runs": 1, "shards": 1, "total": 1}}
	return body
}

func TestUnadmittedProducerCannotProduceATargetPass(t *testing.T) {
	// Not parallel: fixture document creation is the next release's staged writer.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	for _, row := range []struct{ name, event, entry, workflow string }{
		{"docs push", "push", ".github/workflows/docs-pages.yaml", ".github/workflows/docs-site.yaml"},
		{"CI manual dispatch", "workflow_dispatch", actionsCIWorkflowPath, actionsCIWorkflowPath},
		{"browser own schedule", "schedule", ".github/workflows/dispatch-browser-nightly.yaml", ".github/workflows/dispatch-browser.yaml"},
		{"browser manual dispatch", "workflow_dispatch", ".github/workflows/dispatch-browser-nightly.yaml", ".github/workflows/dispatch-browser.yaml"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			issue := issueOfProject(t, rig.handler, actionsProject, "An unadmitted producer establishes no pass", ":::check{#target ci_target=\"//example:checks_test\" negative_control=\"Fail the target.\"}\nThe target proves this check.\n:::\n")
			writeHead(t, rig.database, actionsRepository, 1, actionsScheduleCommit, "open", issue)
			token := rig.actionsToken(t, actionsProbeOwnClaims, scheduledRun, func(claims map[string]any) {
				claims["event_name"] = row.event
				claims["workflow_ref"] = actionsRepository + "/" + row.entry + "@refs/heads/main"
				claims["job_workflow_ref"] = actionsRepository + "/" + row.workflow + "@refs/heads/main"
			})
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", completeTargetReportBody(actionsScheduleCommit), token)
			if response.Code != http.StatusForbidden {
				t.Fatalf("unadmitted %s/%s: status=%d body=%s", row.event, row.entry, response.Code, response.Body.String())
			}
			var stored int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from ci_target_reports`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 {
				t.Fatalf("unadmitted producer stored %d report headers", stored)
			}
			read := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
			if read.Code != http.StatusOK {
				t.Fatalf("read current target: %d %s", read.Code, read.Body.String())
			}
			answer := decodeBody[issueCheckResults](t, read)
			if len(answer.Checks) != 1 || answer.Checks[0].CI == nil || answer.Checks[0].CI.State != "no_result" || answer.Checks[0].PassStands.Answer == "yes" {
				t.Fatalf("unadmitted producer produced a pass: %s", read.Body.String())
			}
		})
	}
}
