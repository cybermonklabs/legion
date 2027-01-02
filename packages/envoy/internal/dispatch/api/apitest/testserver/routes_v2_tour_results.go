//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
	reads := func(query url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"id": tour.Result(t, tour.Issue(t))}, Query: query, As: TourPerson("alice")}
		}
	}
	records := func(query url.Values, body map[string]any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
			sent := apitest.ResultBody("k1", "pass", apitest.HeadCommit, body)
			sent["issue"] = issue.Key
			return TourRequest{Query: query, Body: sent, As: TourPerson("alice")}
		}
	}
	missing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ResultNotFound}}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/results", Status: http.StatusOK, Setup: lists(nil)},
		{
			Method: http.MethodGet, Pattern: "/results", Name: "with the standing of each row", Status: http.StatusOK,
			Setup: lists(url.Values{"include": {"standing"}}),
		},
		{Method: http.MethodPost, Pattern: "/results", Status: http.StatusCreated, Setup: records(nil, nil)},
		{
			Method: http.MethodPost, Pattern: "/results", Name: "dry run", Status: http.StatusOK,
			Setup: records(url.Values{"dry_run": {"true"}}, nil),
		},
		{Method: http.MethodGet, Pattern: "/results/{id}", Status: http.StatusOK, Setup: reads(nil), Missing: missing},
		{
			Method: http.MethodGet, Pattern: "/results/{id}", Name: "with its standing", Status: http.StatusOK,
			Setup: reads(url.Values{"include": {"standing"}}), Missing: missing,
		},
	}
}
