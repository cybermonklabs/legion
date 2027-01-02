//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("design-gate-changes", designGateChangesTourSteps) }

func designGateChangesTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodGet, Pattern: "/design-gate-changes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			apitest.SeedExec(t, tour.Database, "a design-gate change of the toured issue",
				`insert into design_gate_changes (issue, changed_at) values ($1, '2026-12-07T10:00:00Z')`, issue.Key)
			return testserver.TourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: testserver.TourPerson("alice")}
		},
	}}
}
