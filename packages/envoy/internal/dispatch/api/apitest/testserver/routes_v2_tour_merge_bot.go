//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

func mergeBotTourSteps() []TourStep {
	day := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {time.Now().UTC().Format(time.DateOnly)}}, As: TourPerson("alice")}
	}
	readiness := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "numbers": {"1"}}, As: TourPerson("alice")}
	}
	shadow := func(t *testing.T, tour *RouteTour) TourRequest {
		previous := api.ServerDepsForTest(tour.Served).MergeWindowRepos
		api.ServerDepsForTest(tour.Served).MergeWindowRepos = []string{"cybermonklabs/legion"}
		testcleanup.Add(t, func() { api.ServerDepsForTest(tour.Served).MergeWindowRepos = previous })
		return day(t, tour)
	}
	unserved := func(t *testing.T, tour *RouteTour) TourRequest {
		request := shadow(t, tour)
		request.Query.Set("repo", "another/repo")
		return request
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/first-readiness", Status: http.StatusOK, Setup: readiness},
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}
