//go:build testhooks

package sight_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func seedHiddenWorkflowChange(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "a plan of HIDDEN's issue",
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', 'sight-hidden-plan', 'plan', 'project', 'live', jsonb_build_object('issue', $1::text), '2026-12-07T12:00:00Z', '{}', 0)`, f.Hidden.Issue)
	apitest.SeedExec(t, tour.Database, "a write of that plan",
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('plan', 'sight-hidden-plan', 'issue', 'value', $1, '2026-12-07T12:00:00Z', '{}', 0)`, f.Hidden.Issue)
}
