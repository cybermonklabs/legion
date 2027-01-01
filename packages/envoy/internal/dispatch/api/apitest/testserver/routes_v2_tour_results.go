//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("results", resultsTourSteps) }

func resultsTourSteps() []TourStep {
	lists := func(parameters url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			tour.Result(t, issue)
			query := url.Values{"issue": {issue.Key}}
			for name, values := range parameters {
				query[name] = values
			}
			return TourRequest{Query: query, As: TourPerson("alice")}
		}
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/results", Status: http.StatusOK, Setup: lists(nil)},
		{
			Method: http.MethodGet, Pattern: "/results", Name: "with the standing of each row", Status: http.StatusOK,
			Setup: lists(url.Values{"include": {"standing"}}),
		},
	}
}
