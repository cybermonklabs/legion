//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() {
	ReadRowDrives["GET /api/v2/controller-feeds/{id}/parts/{offset}"] = apitest.RowDrive{
		Target:     "/api/v2/controller-feeds/1/parts/0",
		FromMemory: "the test reader has no authenticated controller session",
		Status:     http.StatusNotFound,
	}
	addTourSteps("controller-feeds", controllerFeedTourSteps)
}

func controllerFeedTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodGet, Pattern: "/controller-feeds/{id}/parts/{offset}", Name: "a caller that proves no controller session",
		Status: http.StatusNotFound,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"id": "1", "offset": "0"}, Query: url.Values{"project": {tour.Project(t)}}, As: TourPerson("alice")}
		},
	}}
}
