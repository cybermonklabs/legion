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
			summary := "/api/v1/issues/" + tour.Issue(t).Key + "/summary"
			return TourRequest{
				Query: url.Values{"read": {summary, "/api/v1/comments/" + uuid.NewString()}},
				As:    TourPerson("alice"),
			}
		},
	}}
}
