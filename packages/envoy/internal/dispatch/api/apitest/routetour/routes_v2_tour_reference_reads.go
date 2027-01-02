//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

func init() {
	addTourSteps("reference-reads", referenceReadsTourSteps)
	addTourSteps("reference-reads, each read", func() []testserver.TourStep { return testserver.ReferenceReadSteps(graph.ReferenceReadRoutes) })
}

func referenceReadsTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodGet, Pattern: "/reference-reads", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			key := tour.Issue(t).Key
			return testserver.TourRequest{
				Query: url.Values{"read": {
					"/api/v1/issues/" + key + "/summary", "/api/v1/comments/" + uuid.NewString(),
					"/api/v2/issues/" + key, "/api/v2/comments/" + uuid.NewString(),
				}},
				As: testserver.TourPerson("alice"),
			}
		},
	}}
}
