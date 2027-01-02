//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("issue-state", issueStateTourSteps) }

func issueStateTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodPut, Pattern: "/issues/{key}/state", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"state": "backlog", "reason": "Keep the state and its reason together.",
			}, As: testserver.TourPerson("alice")}
		},
		Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}
