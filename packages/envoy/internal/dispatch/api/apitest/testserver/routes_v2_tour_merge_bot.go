//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

func mergeBotTourSteps() []TourStep {
	day := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {time.Now().UTC().Format(time.DateOnly)}}, As: TourPerson("alice")}
	}
	readiness := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "numbers": {"1"}}, As: TourPerson("alice")}
	}
	state := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "at": {time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)}}, As: TourPerson("alice")}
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
	reports := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "commit": {"0123456789abcdef0123456789abcdef01234567"}}, As: TourPerson("alice")}
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/first-readiness", Internal: true, Status: http.StatusOK, Setup: readiness},
		{Method: http.MethodGet, Pattern: "/merge-bot/state", Internal: true, Status: http.StatusOK, Setup: state},
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Internal: true, Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Internal: true, Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Internal: true, Status: http.StatusOK, Setup: reports},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Internal: true, Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Internal: true, Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Internal: true, Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Status: http.StatusOK, Setup: reports},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}
