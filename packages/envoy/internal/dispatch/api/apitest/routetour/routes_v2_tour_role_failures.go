//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("role-failures", roleFailuresTourSteps) }

func roleFailuresTourSteps() []testserver.TourStep {
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	return []testserver.TourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.RoleFailureRecord(tour.Issue(t), testserver.TourRoleFailure())
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Name: "a failure the issue holds",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				request := testserver.RoleFailureRecord(tour.Issue(t), testserver.TourRoleFailure())
				route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPost, Pattern: "/issues/{key}/role-failures"})
				if recorded := tour.Send(t, route, request, ""); recorded.Code != http.StatusCreated {
					t.Fatalf("record an agent failure of %s: %d %s", request.Path["key"], recorded.Code, recorded.Body.String())
				}
				return request
			},
			Missing: issueMissing,
		},
	}
}
