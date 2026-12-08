package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func embeddedMigrations(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("../migrations")
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".up.sql") {
			want++
		}
	}
	if want == 0 {
		t.Fatal("../migrations holds no .up.sql file, so there is nothing to compare the copy with")
	}
	return want
}

// testLogin is a login of a test's own on a server (newLogin). Its fields are named, not embedded,
// so it has no String method: a call that hands testdb.DatabaseOn the login's URL as
// login.String() does not compile, and a test makes a database as the login through databaseOn,
// whose drop of the database runs through the server's login.
type testLogin struct {
	// url is the server's URL as the login: what the login connects with, and what its template is
	// made through (template).
	url url.URL
	// adminURL is the server's URL as the server's login, naming the empty database of the test's
	// own (prefix_admin_<hex>) that newLogin's statements, and the drops of the databases the login
	// owns, run in.
	adminURL string
}

// role is the login's role name, the user of its URL.
func (l testLogin) role() string { return l.url.User.Username() }

// newLogin makes a login of the test's own on server, with CREATEDB and a random password, named
// prefix, an underscore and 16 random hex digits, and returns it (testLogin). No template of the
// login is on the server until something asks for one (template). Once it has made the login it
// grants the login to server's login, with INHERIT, so server's login holds the login's
// privileges, among them the owner's right to drop each database the login owns. The grant goes
// with the login when the login is dropped.
//
// When t ends it drops, through server's login, every database the login still owns: its template
// and every copy or build of it that no other cleanup dropped. Then it drops the login.
// `drop database … with (force)` ends every other backend on the database, and server's login may
// end more of them than the login may: the superuser of CI and of ownServer may end every backend,
// and the issue pod's legion_test, which holds pg_signal_backend
// (packages/daemon/docker/legion-testpg), every backend but a superuser's. The login itself may end
// only its own role's backends, so its own drop fails with "permission denied to terminate process"
// (SQLSTATE 42501) while an autovacuum worker, which has no role, or another role's connection is
// on the database, and the login, which then still owns the database, cannot be dropped. The
// cleanup is registered as soon as the login exists, before the grant and before the login makes
// anything, so it drops the login whatever fails after its create, and runs after the drop of each
// database the login makes (databaseOn's cleanup and testdb.DatabaseOn's).
//
// Its own statements, all as server's login, run in an empty database of the test's own
// (prefix_admin_<hex>, testdb.DatabaseOn) that it makes before the login, never in the database
// server names or in the server's postgres database: logins and pg_database are the server's, the
// same from any of its databases. The drops of the databases the login owns run there too, from
// newLogin's cleanup and from databaseOn's. server's login owns that database, so the cleanup
// leaves it, and its drop, registered before the cleanup, runs after it.
func newLogin(t *testing.T, server url.URL, prefix string) testLogin {
	t.Helper()
	ctx := context.Background()
	role, err := testdb.NewDatabaseName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	password := hex.EncodeToString(secret)
	adminURL := testdb.DatabaseOn(t, server.String(), "", prefix+"_admin")
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test's own database on the server: %v", err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "create role "+role+" login createdb password '"+password+"'"); err != nil {
		t.Fatalf("create the login %s: %v", role, err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		admin, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			t.Errorf("connect as the server's login to drop the login %s and what it owns: %v", role, err)
			return
		}
		defer admin.Close(ctx)
		rows, err := admin.Query(ctx, "select datname from pg_database where datdba = (select oid from pg_roles where rolname = $1)", role)
		var owned []string
		if err == nil {
			owned, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Errorf("list the databases the login %s owns: %v", role, err)
		}
		for _, name := range owned {
			dropDatabase(t, admin, name)
		}
		if _, err := admin.Exec(ctx, "drop role if exists "+role); err != nil {
			t.Errorf("drop the login %s: %v", role, err)
		}
	})
	if _, err := admin.Exec(ctx, "grant "+role+" to current_user with inherit true"); err != nil {
		t.Fatalf("grant the login %s to the server's login: %v", role, err)
	}
	login := server
	login.User = url.UserPassword(role, password)
	return testLogin{url: login, adminURL: adminURL}
}

// newBootstrapLogin can create databases and prepare the two fixed application
// roles, but is not a superuser. Its template still cannot be copied by an
// unrelated ordinary login.
func newBootstrapLogin(t *testing.T, server url.URL, prefix string) testLogin {
	t.Helper()
	login := newLogin(t, server, prefix)
	admin, err := pgx.Connect(context.Background(), testdb.DatabaseURL(server, lockDatabase))
	if err != nil {
		t.Fatalf("connect to prepare the bootstrap administrator: %v", err)
	}
	defer admin.Close(context.Background())
	release, err := takeTemplateLock(admin)
	if err != nil {
		t.Fatal(err)
	}
	defer release(context.Background())
	if err := prepareFixedRoles(context.Background(), admin); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"alter role " + pgx.Identifier{login.role()}.Sanitize() + " createrole",
		"grant cipher_migrate,cipher_serving to " + pgx.Identifier{login.role()}.Sanitize() + " with inherit false,set true,admin true",
	} {
		if _, err := admin.Exec(context.Background(), statement); err != nil {
			t.Fatalf("prepare the bootstrap administrator: %v", err)
		}
	}
	return login
}

// databaseOn is testdb.DatabaseOn as the login: it makes a database of t's own as the login, which
// owns it, empty or a copy of template, and returns its URL as the login with each of set added.
// Its cleanup, registered after testdb.DatabaseOn's, runs before it, as cleanups run last in, first
// out, and drops the database through the server's login (dropDatabase), which may end other roles'
// backends on it, where the login may end only its own role's (newLogin says which).
// testdb.DatabaseOn's own drop, which runs as the login, then finds no database to drop and ends no
// backend. The database's name is the path of the URL testdb.DatabaseOn returns (databaseName).
func (l testLogin) databaseOn(t *testing.T, template, prefix string, set ...string) string {
	t.Helper()
	databaseURL := testdb.DatabaseOn(t, l.url.String(), template, prefix, set...)
	name := databaseName(t, databaseURL)
	t.Cleanup(func() {
		ctx := context.Background()
		admin, err := pgx.Connect(ctx, l.adminURL)
		if err != nil {
			t.Errorf("connect as the server's login to drop the database %s: %v", name, err)
			return
		}
		defer admin.Close(ctx)
		dropDatabase(t, admin, name)
	})
	return databaseURL
}

// dropDatabase drops the database name through conn, a connection as the server's login
// (testLogin.adminURL), with force: the drop ends every other backend on the database, or fails
// where one of them is a backend the server's login may not end (newLogin says which it may end).
// Where the drop fails it fails t with the statement and Postgres's error. It is the drop of both
// cleanups of a login's databases, newLogin's and databaseOn's.
func dropDatabase(t *testing.T, conn *pgx.Conn, name string) {
	t.Helper()
	statement := "drop database if exists " + pgx.Identifier{name}.Sanitize() + " with (force)"
	if _, err := conn.Exec(context.Background(), statement); err != nil {
		t.Errorf("%s: %v", statement, err)
	}
}

// databaseName is the name of the database databaseURL names: its path without the leading slash,
// as testdb.DatabaseURL writes it. A URL that does not parse fails t, and none of it is printed.
func databaseName(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the URL of the test's own database does not parse")
	}
	return strings.TrimPrefix(parsed.Path, "/")
}

// holdTemplateLock takes the template lock, templateLockKey as takeTemplateLock takes it, on a
// connection of its own to databaseURL and returns that connection, which a cleanup closes when t
// ends, giving the lock back where the test has not. Postgres keeps an advisory lock per database,
// so builders wait for what it holds only where databaseURL names the server's lockDatabase.
func holdTemplateLock(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect the holder of the template lock: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "select pg_advisory_lock(hashtext($1))", templateLockKey); err != nil {
		t.Fatalf("take the template lock: %v", err)
	}
	return conn
}
