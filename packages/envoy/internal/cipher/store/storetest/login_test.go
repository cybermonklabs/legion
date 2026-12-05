package storetest

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// A second login with CREATEDB runs the broker's tests on a server where another login already
// made the template of the same migration set: URL says the server's login needs CREATEDB, and
// every later run of the same migration set on that server finds the template that is there.
// Postgres copies a database only for its owner, for a superuser, or for any login where the
// database is marked a template (datistemplate), and a template is left unmarked, so the one the
// first login made refuses every other login ("permission denied to copy database"): the second
// login's test database is a copy of a template of that login's own (template), and records every
// migration the store embeds. The test makes the second login, has the server URL's login find or
// make its template first, then copies the second login's template and reads the migrations it
// holds.
func TestASecondLoginGetsADatabaseWhereAnotherLoginMadeTheTemplate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw := serverURL(t)
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse", DatabaseURLEnv)
	}
	want := embeddedMigrations(t)
	template(t, raw)

	// Made before the second login makes anything, so newLogin's cleanup, which drops the second
	// login's template and every copy it still owns and then the login, runs after each copy's own
	// drop.
	second := newLogin(t, *server, "broker_login_test")
	raw = second.String()
	dsn := testdb.DatabaseOn(t, raw, template(t, raw), "broker_test", "search_path="+testSchema)
	dropCopyUnforced(t, raw, dsn)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect as the second login to its test database: %v", err)
	}
	defer conn.Close(ctx)
	var recorded int
	if err := conn.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&recorded); err != nil {
		t.Fatalf("read the second login's copy's applied migrations: %v", err)
	}
	if recorded != want {
		t.Fatalf("the second login's copy records %d migrations, want the %d the store embeds", recorded, want)
	}
}

// dropCopyUnforced registers a cleanup that drops the database dsn names as login, the URL of the
// login that made it on another database of the server: it ends the copy's client sessions, then
// runs a plain drop, as newLogin's cleanup drops what a login owns. It runs before the forced drop
// of testdb.DatabaseOn's cleanup, registered before it, which then finds no database to drop. A
// forced drop ends every backend, an autovacuum worker too, and Postgres refuses that to a login
// that is not a superuser ("permission denied to terminate process", SQLSTATE 42501), while a
// plain drop sends each autovacuum worker in the database SIGTERM itself. testdb's own drop stays
// forced, since a drop of two statements there leaves a pool that reconnects between them a way to
// hold the database.
func dropCopyUnforced(t *testing.T, login, dsn string) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the URL of the second login's copy does not parse")
	}
	name := strings.TrimPrefix(parsed.Path, "/")
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, login)
		if err != nil {
			t.Errorf("connect as the second login to drop its copy %s: %v", name, err)
			return
		}
		defer conn.Close(ctx)
		const terminate = "select pg_terminate_backend(pid) from pg_stat_activity where datname = $1 and pid <> pg_backend_pid() and backend_type = 'client backend'"
		if _, err := conn.Exec(ctx, terminate, name); err != nil {
			t.Errorf("end the client sessions of the second login's copy %s: %v", name, err)
		}
		statement := "drop database if exists " + pgx.Identifier{name}.Sanitize()
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Errorf("%s: %v", statement, err)
		}
	})
}
