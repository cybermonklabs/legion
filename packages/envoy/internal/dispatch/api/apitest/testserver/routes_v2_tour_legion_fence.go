//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func init() { addTourSteps("legion-fence", legionFenceTourSteps) }

func legionFenceTourSteps() []TourStep {
	return []TourStep{
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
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
