//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("parent-approvals", parentApprovalsTourSteps) }

func parentApprovalsTourSteps() []TourStep {
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/parent-approvals", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				parent := tour.stepIssue(t, "/issues/{key}/parent-approvals")
				request, spec := ParentApprovalCreateRequest(t, tour.Handler, parent.Key, tour.BrokerSays)
				AwaitSettled(t, tour.Database, spec)
				return request
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
	}
}
