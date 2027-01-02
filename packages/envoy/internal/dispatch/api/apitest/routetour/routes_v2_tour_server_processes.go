//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("server-processes", serverProcessesTourSteps) }

func serverProcessesTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK,
		Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{As: testserver.TourPerson("alice")}
		},
	}}
}
