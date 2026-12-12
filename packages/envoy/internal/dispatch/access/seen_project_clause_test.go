package access

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheSeenProjectClausePassesTheRowsProjectClausePasses: SeenProjectClause, the membership
// test an index can serve, passes exactly the project rows ProjectClause passes, PUB public and
// PRIV and OTHER private, for the server's own viewer, for every seeded caller as Resolve answers
// it (some of the projects, a private one among them), for olga, the owner of every seeded
// project, whose person sees each of them, and for a viewer that sees none. Only the server's
// viewer passes every row: olga is still tested by membership, so NOPE, a key outside her list
// that no project holds, fails for her and passes for the server.
func TestTheSeenProjectClausePassesTheRowsProjectClausePasses(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	const (
		byServer = "the server's own viewer"
		byOlga   = "olga, who sees every seeded project"
		byNobody = "a viewer that sees no project"
	)
	resolve := func(name string, actor model.Actor) model.Viewer {
		t.Helper()
		viewer, err := Resolve(ctx, database.Pool, actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", name, err)
		}
		return viewer
	}
	viewers := map[string]model.Viewer{
		byServer: *model.ServerViewer,
		byOlga:   resolve(byOlga, cookie(olga)),
		byNobody: {AnyPrivate: true},
	}
	if viewer := viewers[byOlga]; viewer.All || !slices.Equal(viewer.Sees, []string{"OTHER", "PRIV", "PUB"}) {
		t.Fatalf("olga resolves as %+v, want a person's viewer (All false) that sees OTHER, PRIV and PUB", viewer)
	}
	if SeenProjects(viewers[byNobody]) == nil {
		t.Fatalf("SeenProjects of a viewer that sees no project = nil, want an empty list")
	}
	for _, caller := range seededCallers() {
		viewers[caller.name] = resolve(caller.name, caller.actor)
	}
	// Each viewer's passed keys under each clause, over the seeded projects and NOPE.
	statement := `select
		coalesce(array_agg(p.key order by p.key) filter (where ` + ProjectClause("p.key", "$1") + `), '{}'),
		coalesce(array_agg(p.key order by p.key) filter (where ` + SeenProjectClause("p.key", "$1", "$2") + `), '{}')
		from (select key from projects union all select 'NOPE') p`
	want := map[string][]string{
		byServer: {"NOPE", "OTHER", "PRIV", "PUB"},
		byOlga:   {"OTHER", "PRIV", "PUB"},
		byNobody: {},
	}
	nope := passes(byServer)
	for name, viewer := range viewers {
		var project, seen []string
		if err := database.Pool.QueryRow(ctx, statement, viewerArg(t, viewer), SeenProjects(viewer)).Scan(&project, &seen); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(seen, project) {
			t.Errorf("%s: SeenProjectClause passes %v, ProjectClause passes %v", name, seen, project)
		}
		if keys, ok := want[name]; ok && !slices.Equal(seen, keys) {
			t.Errorf("%s: SeenProjectClause passes %v, want %v", name, seen, keys)
		}
		if got := slices.Contains(seen, "NOPE"); got != nope[name] {
			t.Errorf("%s: SeenProjectClause over NOPE = %t, want %t: only the server's viewer passes every row", name, got, nope[name])
		}
	}
}
