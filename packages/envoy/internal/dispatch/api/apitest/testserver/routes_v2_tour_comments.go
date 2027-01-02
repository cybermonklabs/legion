//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("comments", commentsTourSteps) }

func commentsTourSteps() []TourStep {
	listed := func(name, key, value string) TourStep {
		return TourStep{
			Method: http.MethodGet, Pattern: "/comments", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Comment(t, issue)
				tour.Comment(t, issue)
				query := url.Values{"issue": {issue.Key}}
				if key != "" {
					query.Set(key, value)
				}
				return TourRequest{Query: query, As: TourPerson("alice")}
			},
		}
	}
	return []TourStep{listed("an issue's", "", ""), listed("an issue's, a page of one", "limit", "1"), listed("an issue's, with their deliveries", "include", "deliveries")}
}
