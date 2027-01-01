//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("approval-request-reviews", approvalRequestReviewTourSteps) }

func approvalRequestReviewTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-request-reviews", Status: http.StatusCreated,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			return TourRequest{
				Path: map[string]string{"id": issue.Document},
				Body: map[string]any{
					"ask_id": tour.ApprovalRequest(t, issue), "state": "changes_requested", "reason": "Add the tour's example.",
					"documents": []map[string]any{{"artifact_id": issue.Document, "version": tour.latestVersion(t, issue.Document)}},
				},
				As: TourPerson("alice"),
			}
		},
		Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}},
	}}
}
