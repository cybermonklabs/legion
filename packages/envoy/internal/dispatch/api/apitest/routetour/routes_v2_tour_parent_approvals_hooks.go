//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("parent-approvals", parentApprovalsTourSteps) }

func parentApprovalsTourSteps() []testserver.TourStep {
	return []testserver.TourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/parent-approvals", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				parent := tour.Issue(t)
				request, spec := testserver.ParentApprovalCreateRequest(t, tour.Handler, parent.Key, tour.BrokerSays)
				testserver.AwaitSettled(t, tour.Database, spec)
				return request
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
	}
}
