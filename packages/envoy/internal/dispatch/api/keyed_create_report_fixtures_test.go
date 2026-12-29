//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func runReportCreateProofFixtures() []createProofFixture {
	const submission = runReportSubmissionPattern
	return []createProofFixture{
		{
			Route: "PUT /api/v2" + submission, Variant: "first-implementer-report", Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				for _, step := range runReportTourSteps() {
					if step.Method == http.MethodPut && step.Pattern == submission {
						return tour, step.Setup(t, tour)
					}
				}
				t.Fatalf("the route tour has no PUT %s", submission)
				return tour, tourRequest{}
			},
			Status: http.StatusOK, Primary: []string{"workflow_run_reports", "handoffs"},
			Source:          "routes_v2_tour_run_reports_test.go: runReportTourSteps; workflow_reports.go: acceptRunReport; handoffs.go: insertHandoff; workflowstore.InsertRunReport",
			NaturalIdentity: "workflow_run_reports (issue_key, run_id, launch, after_receipt); acceptRunReport answers the stored receipt for identical facts and refuses other facts",
			ExpectEvents: func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
					var receipt report.Receipt
					if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil {
						t.Fatal(err)
					}
					owner := "issue:" + request.Path["key"]
					return []createProofExpectedEvent{
						createProofEventFields("handoff.recorded", owner, map[string]any{"handoff_id": receipt.HandoffID, "phase": "implement", "version": 1}),
						createProofEventFields(report.Event, owner, map[string]any{"run": request.Path["run"], "receipt": receipt.ID}),
					}
				}
			},
		},
	}
}
