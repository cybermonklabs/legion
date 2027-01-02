package access

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

const roleClauseStatement = `select coalesce(array_agg(asked.role order by asked.role), '{}') from unnest($2::text[]) asked(role) where `

// TestARoleStaysHiddenFromARequestWhereItsProjectAndItsHoldersAre: a request sees neither the row of a hidden project nor
// the tuple of a hidden holder, and still must not take the role for one of no project, or one that nobody holds. A limited member
// is passed the role of an agent that they signed in to, and not of one that only their token named.
func TestARoleStaysHiddenFromARequestWhereItsProjectAndItsHoldersAre(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		update projects set created_at = '2026-01-01';
		insert into session_projects_filled default values;
		insert into agent_sessions (id, project_key, placed_by_broker, person) values
			('hidden-holder', 'PRIV', true, 'carol@example.com'), ('seen-holder', 'PUB', true, 'alice@example.com'),
			('own-holder', null, false, 'bob@other.example'), ('named-holder', null, false, 'bob@other.example');
		insert into session_owners (session_id, login) values ('own-holder', 'bob@other.example');
		insert into session_projects (session_id, project_key) values ('hidden-holder', 'PRIV'), ('seen-holder', 'PUB') on conflict do nothing;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'role', held.role, 'held_by', 'session', held.session, '2026-01-01', '{"kind":"system","id":"test"}', held.event, held.asserted
			from (values
				('legion-priv-tester', 'hidden-holder', 1, true),
				('hidden-reviewer', 'hidden-holder', 1, true), ('own-reviewer', 'own-holder', 1, true), ('named-reviewer', 'named-holder', 1, true),
				('shared-reviewer', 'hidden-holder', 1, true), ('shared-reviewer', 'seen-holder', 2, true),
				('former-reviewer', 'hidden-holder', 1, true), ('former-reviewer', 'hidden-holder', 2, false)) held(role, session, event, asserted)
			order by held.event;
		alter table graph_tuples enable row level security;
		create policy names_a_seen_session on graph_tuples using
			(to_kind <> 'session' or exists (select from public.agent_sessions seen where seen.id = to_id))`); err != nil {
		t.Fatal(err)
	}
	cut, err := asof.ParseCut("2026-02-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	roles := []string{"former-reviewer", "free-reviewer", "hidden-reviewer", "legion-nowhere-worker", "legion-priv-tester", "legion-priv-worker",
		"legion-pub-worker", "named-reviewer", "own-reviewer", "shared-reviewer"}
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		want   []string
	}{
		{"a full member outside the project", model.Viewer{Person: "alice@example.com", Open: true, AnyPrivate: true, Sees: []string{"PUB"}},
			[]string{"former-reviewer", "free-reviewer", "legion-nowhere-worker", "legion-pub-worker", "named-reviewer", "own-reviewer", "shared-reviewer"}},
		{"a full member who sees it", model.Viewer{Person: "carol@example.com", Open: true, AnyPrivate: true, Sees: []string{"PRIV", "PUB"}}, roles},
		{"a limited member outside it", model.Viewer{Person: "bob@other.example", Restricted: true, AnyPrivate: true, Sees: []string{"PUB"}},
			[]string{"legion-pub-worker", "own-reviewer"}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			asRequest := store.WithViewer(ctx, store.Viewer{Person: reader.viewer.Person, Open: reader.viewer.Open, Sees: reader.viewer.Sees})
			read := func(q store.Queryer, clause string) []string {
				t.Helper()
				var got []string
				if err := q.QueryRow(asRequest, roleClauseStatement+clause, VisibilityArgument(reader.viewer), roles).Scan(&got); err != nil {
					t.Fatal(err)
				}
				return got
			}
			if got := read(database.Pool, RoleClause("asked.role", "$1")); !slices.Equal(got, reader.want) {
				t.Errorf("the tables' owner passes the roles %q, want %q", got, reader.want)
			}
			if got := read(requests.Pool, RoleClause("asked.role", "$1")); !slices.Equal(got, reader.want) {
				t.Errorf("a request passes the roles %q, want %q", got, reader.want)
			}
			if got := read(requests.Pool, "not "+RoleClause("asked.role", "$1")); len(got) != len(roles)-len(reader.want) {
				t.Errorf("a request hides the roles %q and passes %d of %d, want each role in one of the two", got, len(reader.want), len(roles))
			}
			asRequest = asof.WithCut(asRequest, cut)
			tx, err := requests.Pool.BeginTx(asRequest, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(asRequest)
			if got := read(tx, RoleClause("asked.role", "$1")); !slices.Equal(got, reader.want) {
				t.Errorf("a read of the past passes the roles %q, want %q", got, reader.want)
			}
		})
	}
}

// TestADeploymentWithNothingPrivateAsksTheOwnerNothingOfARole: with functions that fail when they run, only a viewer from
// whom something can be hidden meets the failure.
func TestADeploymentWithNothingPrivateAsksTheOwnerNothingOfARole(t *testing.T) {
	t.Parallel()
	database := seedAccess(t)
	ctx := t.Context()
	for _, function := range []string{
		`public.dispatch_project_hidden_private(project_key text, projects text[])`,
		`public.dispatch_role_held_hidden(asked text, reader jsonb)`,
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `create or replace function `+function+` returns boolean language plpgsql stable as $$ begin raise exception 'asked'; end $$`); err != nil {
			t.Fatal(err)
		}
		read := func(private bool) (got []string, err error) {
			viewer := VisibilityArgument(model.Viewer{Person: "alice@example.com", Open: true, AnyPrivate: private, Sees: []string{"PUB"}})
			err = tx.QueryRow(ctx, roleClauseStatement+RoleClause("asked.role", "$1"), viewer, []string{"free-reviewer", "legion-pub-worker"}).Scan(&got)
			return got, err
		}
		if got, err := read(false); err != nil || len(got) != 2 {
			t.Errorf("with nothing private a full member passes %q, %v; want both roles and no call of %s", got, err, function)
		}
		if _, err := read(true); err == nil {
			t.Errorf("with something private the clause does not call %s, so this test proves nothing", function)
		}
	}
}
