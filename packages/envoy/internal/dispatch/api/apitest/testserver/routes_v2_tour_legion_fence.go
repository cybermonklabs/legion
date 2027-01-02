//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("legion-fence", legionFenceTourSteps) }

func legionFenceTourSteps() []TourStep {
	alice := TourPerson("alice")
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.Project(t)}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Name: "a raised fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				raise := tour.LegionFenceRaise(t, project, 2)
				if raised := tour.Send(t, tour.RequireMounted(t, http.MethodPut, "/projects/{key}/legion/fence"), raise, ""); raised.Code != http.StatusOK {
					t.Fatalf("raise %s's fence to 2: %d %s", project, raised.Code, raised.Body.String())
				}
				return TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return tour.LegionFenceRaise(t, tour.Project(t), 1)
			},
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/fence", Internal: true, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return tour.LegionFenceRaise(t, tour.Project(t), 1)
			},
		},
	}
}

func (tour *RouteTour) LegionFenceRaise(t *testing.T, project string, epoch int64) TourRequest {
	t.Helper()
	caller := NewBrokerCaller(t)
	token := "a-tour-daemon-token-" + uuid.NewString()
	tour.BrokerSays(token, LiveDaemonTokenOf(caller.Jkt, project))
	return TourRequest{
		Path: map[string]string{"key": project},
		Body: map[string]any{"epoch": epoch},
		As:   TourCaller{Token: token, Broker: caller},
	}
}
