//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("requirements-as-nodes", requirementsAsNodesTourSteps) }

func requirementsAsNodesTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/requirements-as-nodes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: TourPerson("alice")}
		},
		Missing: []TourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}},
	}}
}
