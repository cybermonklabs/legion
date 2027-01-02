//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const tourVerificationRepo = "acme/verified"

func init() { addTourSteps("verification", verificationTourSteps) }

func verificationTourSteps() []TourStep {
	query := func(number int) TourRequest {
		return TourRequest{Query: url.Values{"repo": {tourVerificationRepo}, "number": {strconv.Itoa(number)}}, As: TourPerson("alice")}
	}
	on := func(t *testing.T, tour *RouteTour) {
		deps := api.ServerDepsForTest(tour.Served)
		previous := deps.Verification
		deps.Verification = true
		testcleanup.Add(t, func() { api.ServerDepsForTest(tour.Served).Verification = previous })
	}
	decided := func(t *testing.T, tour *RouteTour) TourRequest {
		on(t, tour)
		issue := tour.Issue(t)
		number := 1000 + int(tour.Keys.Add(1))
		if err := delivery.UpsertPullRequestHead(t.Context(), tour.Database.Pool, nil, delivery.PullRequestHead{
			Repo: tourVerificationRepo, Number: number, HeadRef: "feature/verified", HeadSHA: apitest.HeadCommit, BaseRef: "main",
			IssueKey: &issue.Key, AttributionSource: "title", AttributionComplete: true, State: "open",
		}); err != nil {
			t.Fatalf("store the head of %s#%d: %v", tourVerificationRepo, number, err)
		}
		return query(number)
	}
	unknown := func(t *testing.T, tour *RouteTour) TourRequest {
		on(t, tour)
		return query(999999)
	}
	unstored := func(t *testing.T, tour *RouteTour) TourRequest {
		request := decided(t, tour)
		request.Query.Set("revision", "999999999")
		return request
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/verification", Name: "setting off", Status: http.StatusNotFound, Setup: func(*testing.T, *RouteTour) TourRequest { return query(1) }},
		{Method: http.MethodGet, Pattern: "/verification", Name: "decided", Status: http.StatusOK, Setup: decided},
		{Method: http.MethodGet, Pattern: "/verification", Name: "no stored head", Status: http.StatusNotFound, Setup: unknown},
		{Method: http.MethodGet, Pattern: "/verification", Name: "a revision that is no stored decision of it", Status: http.StatusNotFound, Setup: unstored},
	}
}
