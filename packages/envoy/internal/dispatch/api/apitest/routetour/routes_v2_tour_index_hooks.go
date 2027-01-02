//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("index", indexTourSteps) }

func indexTourSteps() []testserver.TourStep {
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "", Name: "a page of it", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"limit": {"2"}, "offset": {"1"}}}
			},
		},
	}
}
