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
				parent := tour.stepIssue(t)
				var fresh TourCaller
				approver := &fresh
				if tour.stepFixture != nil {
					approver = &tour.stepFixture.parentApprover
				}
				request, spec := parentApprovalCreateRequest(t, tour.Handler, parent.Key, tour.BrokerSays, approver)
				AwaitSettled(t, tour.Database, spec)
				return request
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
	}
}
