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
			Status: http.StatusOK, Stores: map[string]int{"workflow_run_reports": 1, "workflow_run_report_acceptances": 1, "handoffs": 1},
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
