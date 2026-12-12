package access

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The caller supplies a message row and an explicit viewer. A second messages read could hide
// that row under RLS and mistake it for an absent source. These synthetic rows deliberately have
// no messages row to reread; the source column and explicit argument alone must decide it.
func TestMessageClauseUsesTheRowsSourceAndExplicitViewerUnderEitherSQLRole(t *testing.T) {
	database := seedAccess(t)
	const id = "7f010000-0000-4000-8000-000000000001"
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		values ('message', $1, 'message', 'project', 'live', now(), '{}', 0, array['person:' || $2::text])`, id, bob); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	// The connection viewer sees PRIV, but the explicit clause viewer in the denied row does
	// not. Both have the same person party, so connection settings cannot mask a source mistake.
	connection := model.Viewer{Person: bob, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true}
	for _, pool := range []*store.Pool{database.Pool, requests.Pool} {
		for _, row := range []struct {
			name   string
			source *string
			viewer model.Viewer
			want   bool
		}{
			{"source hidden", new("PRIV"), model.Viewer{Person: bob, AnyPrivate: true}, false},
			{"source visible", new("PRIV"), connection, true},
			{"ordinary conversation", nil, model.Viewer{Person: bob, AnyPrivate: true}, true},
			{"source member not a party", new("PRIV"), model.Viewer{Person: carol, Sees: []string{"PRIV"}, AnyPrivate: true}, false},
			{"all-public", new("PUB"), model.Viewer{Person: bob, Open: true, Sees: []string{"PUB"}}, true},
		} {
			var got bool
			if err := pool.QueryRow(store.WithViewer(context.Background(), connection), `select `+MessageClause("m", "$1")+`
				from (select $2::uuid as id, null::text as issue_key, $3::text as source_project) m`, viewerArg(t, row.viewer), id, row.source).Scan(&got); err != nil {
				t.Fatalf("%s (request role %t): %v", row.name, pool.IsRequest(), err)
			}
			if got != row.want {
				t.Errorf("%s (request role %t): MessageClause = %t, want %t", row.name, pool.IsRequest(), got, row.want)
			}
		}
	}
}
