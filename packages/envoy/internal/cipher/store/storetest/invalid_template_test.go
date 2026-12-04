package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestAnInvalidTemplateIsMadeAgain checks that the harness rebuilds a template marked invalid by
// an interrupted drop (datconnlimit = -2) and copies all its migrations. It uses ownServer so the
// catalog update cannot invalidate a template another test process uses. ownServer's login,
// postgres, is the cluster's bootstrap superuser, which Postgres requires for an update of
// pg_database (ownServer itself skips outside CI through testdb.SkipOutsideCI when no local
// server can start).
//
// Control: remove "and datconnlimit <> -2" from makeTemplate's find, and urlOn tries to copy
// the invalid template, which Postgres refuses ("cannot use invalid database") before the test
// checks the catalog again.
func TestAnInvalidTemplateIsMadeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := ownServer(t)
	admin, err := pgx.Connect(ctx, testdb.DatabaseURL(server, lockDatabase))
	if err != nil {
		t.Fatalf("connect to the test's own Postgres server: %v", err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })

	// Build as if a prior process had left the template on disk, without caching it in templates.
	name, err := makeTemplate(server.String())
	if err != nil {
		t.Fatalf("make the initial template: %v", err)
	}
	tag, err := admin.Exec(ctx, "update pg_database set datconnlimit = -2 where datname = $1", name)
	if err != nil {
		t.Fatalf("mark template %s invalid: %v", name, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("mark template %s invalid: updated %d rows, want 1", name, tag.RowsAffected())
	}

	t.Cleanup(func() { templates.Delete(testdb.ServerKey(server.String())) })
	dsn := urlOn(t, server.String())

	var valid bool
	if err := admin.QueryRow(ctx, "select datconnlimit <> -2 from pg_database where datname = $1", name).Scan(&valid); err != nil {
		t.Fatalf("read whether template %s is valid after the copy: %v", name, err)
	}
	if !valid {
		t.Fatalf("template %s is still invalid after the copy", name)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to the copy of the rebuilt template: %v", err)
	}
	defer conn.Close(ctx)
	var recorded int
	if err := conn.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&recorded); err != nil {
		t.Fatalf("read the copy's applied migrations: %v", err)
	}
	if want := embeddedMigrations(t); recorded != want {
		t.Fatalf("the copy records %d migrations, want the %d the store embeds", recorded, want)
	}
}
