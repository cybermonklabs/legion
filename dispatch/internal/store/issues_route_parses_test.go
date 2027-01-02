package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

const issuesRouteParsesMigration = "_issues_route_parses.up.sql"

func TestTheDatabaseRefusesARouteThatDoesNotParse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	guard := 0
	for _, migration := range migrations {
		if strings.HasSuffix(migration.Name, issuesRouteParsesMigration) {
			guard = migration.Version
		}
	}
	if guard == 0 {
		t.Fatalf("no embedded migration's name ends in %s", issuesRouteParsesMigration)
	}
	store := openMigratedTestStore(t, migrationBefore(t, guard))
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	refused := func(err error) bool {
		state := ReadSQLState(err)
		return state.Is(pgerrcode.CheckViolation) && state.PgError().ConstraintName == "issues_route_parses"
	}
	exec(`insert into projects (key, name, default_assignee, next_number) values ('ROUTE', 'Routed', 'alice', 20)`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank, route) values
		('ROUTE-1', 'ROUTE', 1, 'Routed nowhere', '{"kind":"user","id":"alice"}', 'a', 'garbage'),
		('ROUTE-2', 'ROUTE', 2, 'Not routed', '{"kind":"user","id":"alice"}', 'b', null)`)
	err = store.migrate(ctx, migrationsThrough(t, guard))
	if !refused(err) || !strings.Contains(err.Error(), `ROUTE-1 with "garbage"`) {
		t.Fatalf("apply %d over a stored route that does not parse: %v, want check_violation on issues_route_parses that names ROUTE-1 and its route", guard, err)
	}
	exec(`update issues set route = '' where key = 'ROUTE-1'`)
	if err := store.migrate(ctx, migrationsThrough(t, guard)); err != nil {
		t.Fatalf("apply %d: %v", guard, err)
	}

	routes := []string{
		"session:abc", "session:A-Z_az09", "session:-", "role:reviewer", "role:a-1", "role:-",
		"", "garbage", "session:", "role:", "session", "role", "session::abc", "role:role:x",
		"Session:abc", "ROLE:reviewer", "role:Reviewer", "role:a_b", "role:a.b", "session:a.b",
		"session:a b", "session:a/b", "session:%", "role:.*", "session:abc\tdef",
		"session:abc\n", "role:abc\n", "\nrole:abc", "session:abc ", " session:abc", "garbage\nrole:abc",
		"session:é", "role:é", "role:\u017fx", "session:\u212a", "role:ab\u0301",
	}
	const insert = `insert into issues (key, project_key, number, title, created_by, rank, route)
		values ('ROUTE-3', 'ROUTE', 3, 'Inserted', '{"kind":"user","id":"alice"}', 'c', $1)`
	const update = `update issues set route = $1 where key = 'ROUTE-2'`
	for _, write := range []struct {
		name, role, statement string
	}{
		{"an insert", "origin", insert},
		{"an update", "origin", update},
		{"an insert under session_replication_role = replica", "replica", insert},
		{"an update under session_replication_role = replica", "replica", update},
	} {
		for _, route := range routes {
			_, parse := model.ParseRoute(route)
			stored := route == "" || parse == nil
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `select set_config('session_replication_role', $1, true)`, write.role); err != nil {
				t.Fatalf("set session_replication_role to %s: %v", write.role, err)
			}
			_, err = tx.Exec(ctx, write.statement, route)
			_ = tx.Rollback(ctx)
			switch {
			case stored && err != nil:
				t.Errorf("%s of the route %q: %v, want it stored, as model.ParseRoute reads it", write.name, route, err)
			case !stored && !refused(err):
				t.Errorf("%s of the route %q: %v, want check_violation on issues_route_parses, as model.ParseRoute refuses it", write.name, route, err)
			}
		}
	}
	exec(`update issues set route = null, title = 'Unrouted' where key = 'ROUTE-1'`)
}
