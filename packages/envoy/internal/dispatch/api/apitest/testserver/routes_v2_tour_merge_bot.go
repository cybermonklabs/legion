//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

func mergeBotTourSteps() []TourStep {
	day := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: TourPerson("alice")}
	}
	shadow := func(t *testing.T, tour *RouteTour) TourRequest {
		previous := api.ServerDepsForTest(tour.Served).MergeWindowRepos
		api.ServerDepsForTest(tour.Served).MergeWindowRepos = []string{"cybermonklabs/legion"}
		previousWorkflow := api.ServerDepsForTest(tour.Served).MergeBotShadowWorkflow
		api.ServerDepsForTest(tour.Served).MergeBotShadowWorkflow = apitest.ShadowWorkflow
		testcleanup.Add(t, func() {
			api.ServerDepsForTest(tour.Served).MergeWindowRepos = previous
			api.ServerDepsForTest(tour.Served).MergeBotShadowWorkflow = previousWorkflow
		})
		return day(t, tour)
	}
	unserved := func(t *testing.T, tour *RouteTour) TourRequest {
		request := shadow(t, tour)
		request.Query.Set("repo", "another/repo")
		return request
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}
