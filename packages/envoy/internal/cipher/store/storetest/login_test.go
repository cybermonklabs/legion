package storetest

import (
	"context"
	"net/url"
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

	// Made before the second login makes anything, so newLogin's cleanup, which drops through the
	// server's login the second login's template and every database it still owns and then the
	// login, runs after the copy's drop, which databaseOn's cleanup runs through the server's login.
	second := newLogin(t, *server, "broker_login_test")
	raw = second.url.String()
	dsn := second.databaseOn(t, template(t, raw), "broker_test", "search_path="+testSchema)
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

// A login of the test's own (newLogin) owns its template and the copies it makes, and a backend of
// another role can be on one of them when the test ends: an autovacuum worker, which has no role,
// or another login's connection. The login's cleanups still drop each such database, and then the
// login. The test has the login make two databases, one that only newLogin's cleanup drops, as
// only it drops the login's template, and one a copy made through databaseOn, and holds a
// connection to each as the server's login past the end of the subtest whose login it is, so the
// login's cleanups run with those backends on the databases, then reads pg_database and pg_roles
// for all three. Control: a drop of either database as the login, which may end only its own
// role's backends, fails on the held backend with "permission denied to terminate process"
// (SQLSTATE 42501) and fails the test; where no cleanup drops the database through the server's
// login, the login then still owns it and cannot be dropped, as in CI job 145692591513.
func TestALoginsCleanupDropsWhatItOwnsWhileAnotherRolesBackendIsOnIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw := serverURL(t)
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse", DatabaseURLEnv)
	}
	// pg_database and pg_roles are the server's, the same from any of its databases, so the login's
	// create statement runs, and the end reads them, in an empty database of this test's own, never
	// in the one the server's URL names.
	admin := testdb.DatabaseOn(t, raw, "", "broker_cleanup_test")
	parent := t
	var role, made, copied string
	t.Run("a login whose databases another role is on", func(t *testing.T) {
		login := newLogin(t, *server, "broker_cleanup_test")
		role = login.role
		var err error
		made, err = testdb.NewDatabaseName("broker_cleanup_test")
		if err != nil {
			t.Fatal(err)
		}
		asLogin, err := url.Parse(admin)
		if err != nil {
			// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
			t.Fatal("the URL of the test's own database does not parse")
		}
		asLogin.User = login.url.User
		owner, err := pgx.Connect(ctx, asLogin.String())
		if err != nil {
			t.Fatalf("connect as the login %s to the test's own database: %v", role, err)
		}
		defer owner.Close(ctx)
		// Nothing but newLogin's cleanup drops this database, as nothing else dropped the login's
		// template in CI job 145692591513.
		for _, statement := range []string{"create database " + made + " strategy file_copy", testdb.WithoutJIT(made)} {
			if _, err := owner.Exec(ctx, statement); err != nil {
				t.Fatalf("%s as the login %s: %v", statement, role, err)
			}
		}
		// A copy made as the login, which databaseOn's cleanup drops before testdb.DatabaseOn's own
		// drop as the login runs.
		copied = databaseName(t, login.databaseOn(t, "", "broker_cleanup_test"))
		for _, name := range []string{made, copied} {
			holder, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, name))
			if err != nil {
				t.Fatalf("connect as the server's login to the database %s: %v", name, err)
			}
			// Closed when the parent ends, so this subtest's cleanups, newLogin's and databaseOn's
			// among them, run while this backend is on the database.
			parent.Cleanup(func() { holder.Close(context.Background()) })
			var on string
			if err := holder.QueryRow(ctx, "select current_database()").Scan(&on); err != nil {
				t.Fatalf("read the database the server's login is on: %v", err)
			}
			if on != name {
				t.Fatalf("the server's login is on the database %s, want %s", on, name)
			}
		}
	})
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the test's own database on the server: %v", err)
	}
	defer conn.Close(ctx)
	var left bool
	for _, name := range []string{made, copied} {
		if err := conn.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", name).Scan(&left); err != nil {
			t.Fatalf("read whether the database %s is on the server: %v", name, err)
		}
		if left {
			t.Errorf("the database %s is still on the server after the cleanups of the login %s, which owns it", name, role)
		}
	}
	if err := conn.QueryRow(ctx, "select exists (select from pg_roles where rolname = $1)", role).Scan(&left); err != nil {
		t.Fatalf("read whether the login %s is on the server: %v", role, err)
	}
	if left {
		t.Errorf("the login %s is still on the server after its cleanup", role)
	}
}
