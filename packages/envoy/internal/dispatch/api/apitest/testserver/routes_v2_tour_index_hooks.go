//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { AddTourSteps("index", indexTourSteps) }

func indexTourSteps() []TourStep {
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "", Name: "a page of it", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"limit": {"2"}, "offset": {"1"}}}
			},
		},
	}
}
