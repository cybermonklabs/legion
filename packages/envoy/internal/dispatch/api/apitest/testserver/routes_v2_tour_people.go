//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("people", peopleTourSteps) }

func peopleTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/people", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
	}
}
