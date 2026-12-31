//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

func init() { addTourSteps("reference-reads", referenceReadsTourSteps) }

func referenceReadsTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodGet, Pattern: "/reference-reads", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			key := tour.Issue(t).Key
			return TourRequest{
				Query: url.Values{"read": {
					"/api/v1/issues/" + key + "/summary", "/api/v1/comments/" + uuid.NewString(),
					"/api/v2/issues/" + key, "/api/v2/comments/" + uuid.NewString(),
				}},
				As: TourPerson("alice"),
			}
		},
	}}
}
