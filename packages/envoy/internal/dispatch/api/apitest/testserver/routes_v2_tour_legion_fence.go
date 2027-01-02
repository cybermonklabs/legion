//go:build testhooks

package testserver

import (
	"testing"

	"github.com/google/uuid"
)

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
