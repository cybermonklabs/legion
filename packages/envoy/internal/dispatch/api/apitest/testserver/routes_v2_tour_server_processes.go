//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("server-processes", serverProcessesTourSteps) }

func serverProcessesTourSteps() []TourStep {
	asAlice := func(*testing.T, *RouteTour) TourRequest { return TourRequest{As: TourPerson("alice")} }
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK, Setup: asAlice},
		{Method: http.MethodGet, Pattern: "/server-processes", Internal: true, Status: http.StatusOK, Setup: asAlice},
	}
}
