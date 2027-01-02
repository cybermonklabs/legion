//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("design-gate-changes", designGateChangesTourSteps) }

func designGateChangesTourSteps() []TourStep {
	day := func(t *testing.T, tour *RouteTour) TourRequest {
		issue := tour.Issue(t)
		apitest.SeedExec(t, tour.Database, "a design-gate change of the toured issue",
			`insert into design_gate_changes (issue, changed_at) values ($1, '2026-12-07T10:00:00Z')`, issue.Key)
		return TourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: TourPerson("alice")}
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: "/design-gate-changes", Internal: true, Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/design-gate-changes", Status: http.StatusOK, Setup: day},
	}
}
