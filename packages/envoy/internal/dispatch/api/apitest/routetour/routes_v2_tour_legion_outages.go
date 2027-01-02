//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("legion-outages", legionOutagesTourSteps) }

func legionOutagesTourSteps() []testserver.TourStep {
	return []testserver.TourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/legion-outages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				project := tour.Project(t)
				return testserver.OutageByItsDaemon(t, tour, project, map[string]any{
					"action": "join", "item": 1, "effect": 1, "kind": "step",
					"subject": project + "-9/a/1/tester/1", "episode": 1, "last_error": "no start error is recorded",
				})
			},
			Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.ProjectScope}},
		},
	}
}
