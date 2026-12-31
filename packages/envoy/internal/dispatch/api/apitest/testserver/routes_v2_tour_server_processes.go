//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("server-processes", serverProcessesTourSteps) }

func serverProcessesTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK,
		Setup: func(*testing.T, *RouteTour) TourRequest {
			return TourRequest{As: TourPerson("alice")}
		},
	}}
}
