//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("workflow-changes", workflowChangesTourSteps) }

func workflowChangesTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodGet, Pattern: "/workflow-changes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			apitest.SeedExec(t, tour.Database, "a plan of the toured issue",
				`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('plan', 'tour-plan', 'plan', 'project', 'live', jsonb_build_object('issue', $1::text), '2026-12-07T10:00:00Z', '{}', 0)`, issue.Key)
			apitest.SeedExec(t, tour.Database, "a write of that plan",
				`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('plan', 'tour-plan', 'issue', 'value', $1, '2026-12-07T10:00:00Z', '{}', 0)`, issue.Key)
			return testserver.TourRequest{Query: url.Values{"day": {"2026-12-07"}}, As: testserver.TourPerson("alice")}
		},
	}}
}
