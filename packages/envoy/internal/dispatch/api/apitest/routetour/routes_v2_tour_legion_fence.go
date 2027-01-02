//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("legion-fence", legionFenceTourSteps) }

func legionFenceTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	projectMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Name: "a raised fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				project := tour.Project(t)
				raise := tour.LegionFenceRaise(t, project, 2)
				if raised := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/projects/{key}/legion/fence"), raise, ""); raised.Code != http.StatusOK {
					t.Fatalf("raise %s's fence to 2: %d %s", project, raised.Code, raised.Body.String())
				}
				return testserver.TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return tour.LegionFenceRaise(t, tour.Project(t), 1)
			},
		},
	}
}
