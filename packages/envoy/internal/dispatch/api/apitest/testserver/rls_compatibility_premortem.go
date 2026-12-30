//go:build testhooks

package testserver

import (
	"testing"
)

func (fixture *CompatibilityPremortemFixture) RequireUnchanged(t *testing.T, tour *RouteTour) {
	t.Helper()
	var state string
	err := tour.Database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'artifacts', (select jsonb_agg(to_jsonb(a) order by a.id) from artifacts a where a.id::text = any($1::text[])),
			'versions', (select jsonb_agg(to_jsonb(v) order by v.artifact_id, v.number) from artifact_versions v where v.artifact_id::text = any($1::text[])),
			'blocks', (select jsonb_agg(to_jsonb(b) order by b.node_id) from document_blocks b where b.artifact_id::text = any($1::text[])),
			'nodes', (select jsonb_agg(to_jsonb(n) order by n.kind, n.id) from graph_nodes n where n.id = any($2::text[]) or split_part(n.id, '#', 1) = any($2::text[])),
			'outgoing', (select jsonb_agg(to_jsonb(g) order by g.seq) from graph_tuples g where g.from_id = any($2::text[]) or split_part(g.from_id, '#', 1) = any($2::text[])),
			'retirements', (select jsonb_agg(to_jsonb(r) order by r.artifact_id) from artifact_retirements r where r.artifact_id::text = any($1::text[]))
		)::text`, fixture.Documents, fixture.RefKeys).Scan(&state)
	if err != nil {
		t.Fatalf("read the reused pre-mortem inputs: %v", err)
	}
	if fixture.state != "" && state != fixture.state {
		t.Fatalf("a caller changed the reused pre-mortem inputs: got %s, want %s", state, fixture.state)
	}
	fixture.state = state
}
