//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("push-locks", pushLocksTourSteps) }

func pushLocksTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodGet, Pattern: "/push-locks", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Query: url.Values{"repository": {apitest.SettlementRepo}, "ref": {"refs/heads/legion/work"}}, As: TourPerson("alice")}
		},
	}}
}
