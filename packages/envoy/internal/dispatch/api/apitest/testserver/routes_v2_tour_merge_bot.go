//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

func mergeBotTourSteps() []TourStep {
	day := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: TourPerson("alice")}
	}
	shadow := func(t *testing.T, tour *RouteTour) TourRequest {
		serveTourWindow(t, tour)
		return day(t, tour)
	}
	unserved := func(t *testing.T, tour *RouteTour) TourRequest {
		request := shadow(t, tour)
		request.Query.Set("repo", "another/repo")
		return request
	}
	settings := func(t *testing.T, tour *RouteTour) TourRequest {
		serveTourWindow(t, tour)
		return TourRequest{Query: url.Values{"include": {"merge_bot"}}, As: TourPerson("alice")}
	}
	stop := func(t *testing.T, tour *RouteTour) TourRequest {
		serveTourWindow(t, tour)
		return TourRequest{Body: map[string]any{"merge_bot": map[string]any{"cybermonklabs/legion": map[string]any{"stopped": true, "reason": "tour"}}},
			As: TourPerson("alice")}
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/settings", Status: http.StatusOK, Setup: settings},
		{Method: http.MethodPatch, Pattern: "/settings", Status: http.StatusOK, Setup: stop},
		{Method: http.MethodGet, Pattern: "/merge-bot/stops", Internal: true, Status: http.StatusOK, Setup: func(*testing.T, *RouteTour) TourRequest {
			return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}}, As: TourPerson("alice")}
		}},
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Status: http.StatusOK, Setup: func(*testing.T, *RouteTour) TourRequest {
			return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "commit": {"0123456789abcdef0123456789abcdef01234567"}}, As: TourPerson("alice")}
		}},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}
