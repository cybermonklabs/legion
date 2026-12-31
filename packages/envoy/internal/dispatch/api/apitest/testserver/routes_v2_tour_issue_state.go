//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("issue-state", issueStateTourSteps) }

func issueStateTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPut, Pattern: "/issues/{key}/state", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			return TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"state": "backlog", "reason": "Keep the state and its reason together.",
			}, As: TourPerson("alice")}
		},
		Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}
