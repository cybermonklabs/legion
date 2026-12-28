package access

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRosterSessionsMatchTheScalarVisibilityRule(t *testing.T) {
	database := seedAccess(t)
	ctx := t.Context()
	// The unplaced session is its person's own only while its history is complete.
	storetest.CompleteSessionHistory(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values
		('public', 'PUB', true, $1, array['PUB','PRIV']),
		('private', 'PRIV', true, $2, array['PRIV','PUB']),
		('unplaced', null, null, $2, array['PRIV'])`, alice, bob); err != nil {
		t.Fatal(err)
	}
	ids := []string{"public", "private", "unplaced", "missing", "public"}
	for _, row := range []struct {
		name   string
		viewer model.Viewer
		want   []string
	}{
		{"full outsider", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, []string{"public", "public", "unplaced", "missing"}},
		{"limited private person", model.Viewer{Person: bob, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, []string{"private", "unplaced"}},
		{"limited unrelated person", model.Viewer{Person: alice, Restricted: true, AnyPrivate: true, Sees: []string{"PRIV"}}, []string{"private"}},
		{"full member, nothing private, sees nothing", model.Viewer{Open: true}, []string{"public", "private", "unplaced", "missing", "public"}},
		{"full member, nothing private, sees one project", model.Viewer{Open: true, Sees: []string{"PUB"}}, []string{"public", "private", "unplaced", "missing", "public"}},
		{"full member, nothing private, sees both projects", model.Viewer{Open: true, Sees: []string{"PRIV", "PUB"}}, []string{"public", "private", "unplaced", "missing", "public"}},
		{"limited member, nothing private, sees nothing", model.Viewer{Person: bob, Restricted: true}, []string{"unplaced"}},
		{"limited member, nothing private, sees one project", model.Viewer{Person: bob, Restricted: true, Sees: []string{"PUB"}}, []string{"public", "unplaced", "public"}},
		{"limited member, nothing private, sees both projects", model.Viewer{Person: bob, Restricted: true, Sees: []string{"PRIV", "PUB"}}, []string{"public", "private", "unplaced", "public"}},
		{"server", *model.ServerViewer, []string{"public", "private", "unplaced", "missing", "public"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := slices.Clone(row.want)
			slices.Sort(want)
			ask := func(sql string) []string {
				t.Helper()
				rows, err := database.Pool.Query(ctx, sql, ids, VisibilityArgument(row.viewer))
				if err != nil {
					t.Fatal(err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				slices.Sort(got)
				return got
			}
			for _, sql := range []string{`select id from (` + RosterSessionsSQL + `) listed`, `select listed.id from unnest($1::text[]) listed(id) where ` + SessionClause("listed.id", "$2")} {
				if got := ask(sql); !slices.Equal(got, want) {
					t.Errorf("sessions=%v; want %v", got, want)
				}
			}
			recorded := slices.DeleteFunc(slices.Clone(want), func(id string) bool { return id == "missing" })
			if got := ask(`select id from (` + RosterSessionsSQL + `) listed where recorded`); !slices.Equal(got, recorded) {
				t.Errorf("sessions with a stored row=%v; want %v", got, recorded)
			}
		})
	}
}
