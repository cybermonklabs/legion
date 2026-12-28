package api

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

type compatibilityPremortemFixture struct {
	rig       premortemRig
	project   string
	documents []string
	refKeys   []string
	state     string
}

// keep takes the inputs as they stand for what a request must leave unchanged.
func (fixture *compatibilityPremortemFixture) keep(t *testing.T, tour *routeTour) {
	t.Helper()
	fixture.state = ""
	fixture.requireUnchanged(t, tour)
}

func (fixture *compatibilityPremortemFixture) requireUnchanged(t *testing.T, tour *routeTour) {
	t.Helper()
	var state string
	err := tour.database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'artifacts', (select jsonb_agg(to_jsonb(a) order by a.id) from artifacts a where a.id::text = any($1::text[])),
			'versions', (select jsonb_agg(to_jsonb(v) order by v.artifact_id, v.number) from artifact_versions v where v.artifact_id::text = any($1::text[])),
			'blocks', (select jsonb_agg(to_jsonb(b) order by b.node_id) from document_blocks b where b.artifact_id::text = any($1::text[])),
			'nodes', (select jsonb_agg(to_jsonb(n) order by n.kind, n.id) from graph_nodes n where n.id = any($2::text[]) or split_part(n.id, '#', 1) = any($2::text[])),
			'outgoing', (select jsonb_agg(to_jsonb(g) order by g.seq) from graph_tuples g where g.from_id = any($2::text[]) or split_part(g.from_id, '#', 1) = any($2::text[])),
			'retirements', (select jsonb_agg(to_jsonb(r) order by r.artifact_id) from artifact_retirements r where r.artifact_id::text = any($1::text[]))
		)::text`, fixture.documents, fixture.refKeys).Scan(&state)
	if err != nil {
		t.Fatalf("read the reused pre-mortem inputs: %v", err)
	}
	if fixture.state != "" && state != fixture.state {
		t.Fatalf("a caller changed the reused pre-mortem inputs: got %s, want %s", state, fixture.state)
	}
	fixture.state = state
}

func compatibilityPremortemRequest(t *testing.T, tour *routeTour) tourRequest {
	t.Helper()
	fixture := tour.compatibilityPremortem
	var rig premortemRig
	if fixture == nil {
		rig = compatibilityLegacyPremortem(t, tour)
		fixture = &compatibilityPremortemFixture{rig: rig, project: tour.projectOf(t, tourIssue{Key: rig.issue})}
		rows, err := tour.database.Pool.Query(t.Context(), `
			select a.id::text, a.ref_key
			from artifacts a join issues i on i.key = a.issue_key
			where i.project_key = $1 and a.slug in ('spec', 'verification-md')
			order by a.id`, fixture.project)
		if err != nil {
			t.Fatalf("read the immutable pre-mortem documents: %v", err)
		}
		type document struct{ id, refKey string }
		documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (document, error) {
			var value document
			err := row.Scan(&value.id, &value.refKey)
			return value, err
		})
		if err != nil || len(documents) != 4 {
			t.Fatalf("read %d immutable pre-mortem documents, want four: %v", len(documents), err)
		}
		for _, document := range documents {
			fixture.documents = append(fixture.documents, document.id)
			fixture.refKeys = append(fixture.refKeys, document.refKey)
		}
		tour.compatibilityPremortem = fixture
	} else {
		fixture.requireUnchanged(t, tour)
		rig = fixture.rig
		name := fmt.Sprintf("graph-premortem-%d.md", tour.keys.Add(1))
		document := uploadDocument(t, tour.handler, "/api/v1/issues/"+rig.issue, name, rig.capture.Document.Markdown)
		awaitSettled(t, tour.database, document.Artifact.ID)
		rig.slug = document.Artifact.Slug
	}
	fixture.requireUnchanged(t, tour)
	return tourRequest{
		Path: map[string]string{"key": rig.issue, "slug": rig.slug},
		Body: map[string]any{"prevented_by": rig.premortemMap(), "dry_run": false},
		As:   tourPerson("alice"),
	}
}

func compatibilityRequirePremortemInputs(t *testing.T, tour *routeTour, route apiRoute) {
	t.Helper()
	if route.Method+" "+route.Pattern != premortemConvertRoute {
		return
	}
	if fixture := tour.compatibilityPremortem; fixture != nil {
		fixture.requireUnchanged(t, tour)
	}
}
