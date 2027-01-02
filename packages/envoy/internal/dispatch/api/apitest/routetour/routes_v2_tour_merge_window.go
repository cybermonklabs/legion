//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("merge-window", mergeWindowTourSteps) }

func mergeWindowTourSteps() []testserver.TourStep {
	day := func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		apitest.SeedExec(t, tour.Database, "a decided merge window event", `insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
			values ('cybermonklabs/legion', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z',
				'held', true, '[{"number": 3, "head": "h3"}]', 'MERGEABLE')
			on conflict do nothing`)
		return testserver.TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: testserver.TourPerson("alice")}
	}
	labels := func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		apitest.SeedExec(t, tour.Database, "a write of the held label", `insert into merge_window_label_writes
			(repo, number, head, action, written_at, outcome)
			values ('cybermonklabs/legion', 7, 'h7', 'add', '2026-12-07T10:00:06Z', 'written')`)
		return testserver.TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: testserver.TourPerson("alice")}
	}
	tail := func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		serveTourWindow(t, tour)
		return testserver.TourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}}, As: testserver.TourPerson("alice")}
	}
	return []testserver.TourStep{
		{Method: http.MethodGet, Pattern: "/merge-window/decisions", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-window/labels", Status: http.StatusOK, Setup: labels},
		{Method: http.MethodGet, Pattern: "/merge-window/tail", Status: http.StatusOK, Setup: tail},
	}
}

func serveTourWindow(t *testing.T, tour *testserver.RouteTour) {
	previous := api.ServerDepsForTest(tour.Served).MergeWindowRepos
	tour.Set(t, sidebyside.State{MergeWindow: &sidebyside.MergeWindow{Repositories: []string{"cybermonklabs/legion"}}})
	testcleanup.Add(t, func() { tour.Set(t, sidebyside.State{MergeWindow: &sidebyside.MergeWindow{Repositories: previous}}) })
}
