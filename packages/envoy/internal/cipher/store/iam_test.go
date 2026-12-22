package store

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testskip"
)

// mintCall is one token a fakeMinter minted: the endpoint and user it was asked for.
type mintCall struct{ endpoint, user string }

// fakeMinter stands in for RDS: it answers token as every connection's password and records what
// each mint was asked for. A test signs in with it to a role whose password is token, so a
// connection that did not sign in with the minted token is refused by Postgres itself.
type fakeMinter struct {
	mu    sync.Mutex
	token string
	calls []mintCall
}

func (m *fakeMinter) mint(_ context.Context, endpoint, user string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, mintCall{endpoint, user})
	return m.token, nil
}

func (m *fakeMinter) set(token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.token = token
}

func (m *fakeMinter) minted() []mintCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]mintCall(nil), m.calls...)
}

// passwordRole creates a login role on the BROKER_TEST_DATABASE_URL server whose password is
// password, and a database of the test's own there (testdb.DatabaseOn) in whose public schema the
// role may create tables, both dropped when t ends. It returns the role's name, that database's
// URL as the server's own login (adminURL), and the same URL signing in as the role with no
// password (databaseURL), as an IAM-form URL does. Postgres asks the role for a password over TCP
// (the test server's pg_hba), so only a connection that brings one signs in. The role's tables are
// in a database of their own because a row that makes migrate wait out a lock timeout holds the
// broker's migration lock, which is database-wide, for all of that wait (emptySchemaStore).
//
// The server's login need not be a superuser. One with CREATEROLE is given ADMIN alone on a role
// it creates (Postgres 16 and later), so it grants the role to itself with INHERIT, which a holder
// signed in as the login needs to lock a table the role owns. A role spans the server, so a
// statement that makes, grants or drops one does the same in any of its databases: those run in a
// first database of the test's own, made empty before the role, never in the one the server's URL
// names. The role's drop is registered as soon as the role exists, after that first database's
// drop and before the role's tables' database is created, and cleanups run last registered first:
// the tables' database's drop runs first and takes what the role owns and was granted there with
// it, so nothing then holds the role; then the role's drop, over the first database, in which the
// role owns nothing and was granted nothing; then the first database's drop.
func passwordRole(t *testing.T, password string) (role, adminURL, databaseURL string) {
	t.Helper()
	raw := testServerURL(t)
	roleURL := testdb.DatabaseOn(t, raw, "", "broker_iam_role")
	role = "broker_iam_test_" + randomSuffix(t)
	adminExec(t, roleURL, "create role "+role+" login password '"+password+"'")
	t.Cleanup(func() { adminExec(t, roleURL, "drop role if exists "+role) })
	adminExec(t, roleURL, "grant "+role+" to current_user with inherit true")
	adminURL = testdb.DatabaseOn(t, raw, "", "broker_iam_test")
	adminExec(t, adminURL, "grant create on schema public to "+role)
	parsed, err := url.Parse(adminURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database's URL does not parse")
	}
	parsed.User = url.User(role)
	return role, adminURL, parsed.String()
}

// endpointOf is the host:port pgx dials for databaseURL, which RDS signs a token for.
func endpointOf(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database's URL does not parse")
	}
	return net.JoinHostPort(parsed.Hostname(), cmp.Or(parsed.Port(), "5432"))
}

// TestOpenSignsEveryNewConnectionInWithAFreshlyMintedToken pins the IAM sign-in: with a token
// minter, every new pooled connection signs in with a token minted for it, for the URL's
// host:port and user, rather than one minted at startup, since an RDS token is good for 15
// minutes and a pool opens connections for as long as the broker runs. The role's password is
// the fake token, so a connection that brought anything else would be refused; and the same URL
// opened without the minter is refused, so the token is what signed in. That refusal is asked
// for first: a server that signs the role in without its password, as one whose pg_hba trusts
// the connection does, cannot tell the token from no password, and the test skips there, except
// on GitHub Actions, where it fails (testskip.SkipOutsideCI).
func TestOpenSignsEveryNewConnectionInWithAFreshlyMintedToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "fake-iam-token-1")
	if s, err := Open(ctx, databaseURL); err == nil {
		s.Pool.Close()
		testskip.SkipOutsideCI(t, "the test server signed the role %s in with no password (its pg_hba trusts the connection), so it cannot tell a minted token from no password: the test needs a server that asks the role for its password", role)
	} else if !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("Open without the token minter = %v, want Postgres to refuse the password", err)
	}
	minter := &fakeMinter{token: "fake-iam-token-1"}

	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatalf("Open with the token minter: %v", err)
	}
	t.Cleanup(s.Pool.Close)
	want := mintCall{endpoint: endpointOf(t, databaseURL), user: role}
	if got := minter.minted(); len(got) != 1 || got[0] != want {
		t.Fatalf("Open minted %+v, want one token for %+v", got, want)
	}

	first, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the pool's first connection: %v", err)
	}
	defer first.Release()
	second, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a second connection while the first is held: %v", err)
	}
	defer second.Release()
	var signedInAs string
	if err := second.QueryRow(ctx, "select current_user").Scan(&signedInAs); err != nil {
		t.Fatalf("read the second connection's user: %v", err)
	}
	if signedInAs != role {
		t.Fatalf("second connection signed in as %q, want %q", signedInAs, role)
	}
	if got := minter.minted(); len(got) != 2 || got[1] != want {
		t.Fatalf("after a second connection the minter was asked for %+v, want a second token for %+v", got, want)
	}
}

// TestMigrateLockWatchSignsInWithAFreshToken pins the lock watch's own connection to the pool's
// sign-in. The watch dials while a migration waits for a lock, from the configuration of the
// connection the migration runs on, which may have signed in up to the pool's connection lifetime
// before, longer than an RDS token lasts. Here the role's password moves on after the migration's
// connection signed in, as a token's expiry would: a watch that reused that connection's token is
// refused and cannot say which lock the migration waited for, while one that mints its own names
// the lock and its holder. The Store migrates under a 2 s lock_timeout of its Locking, on the
// real clock, so the row waits out none of production's 5 s, and the watch, which reads every
// 80 ms (a 25th of the Timeout), still dials and reads within the wait when the whole tree loads
// the pod; the error's Timeout says the bound was the Store's.
func TestMigrateLockWatchSignsInWithAFreshToken(t *testing.T) {
	ctx := context.Background()
	role, adminURL, databaseURL := passwordRole(t, "fake-iam-token-1")

	minter := &fakeMinter{token: "fake-iam-token-1"}
	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatalf("Open with the token minter: %v", err)
	}
	t.Cleanup(s.Pool.Close)
	s.locking = pgmigrate.Locking{Timeout: 2 * time.Second}
	if _, err := s.Pool.Exec(ctx, "create table guard_held (id integer)"); err != nil {
		t.Fatalf("create the held table: %v", err)
	}
	holder, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, "lock table guard_held in access share mode"); err != nil {
		t.Fatalf("hold the table: %v", err)
	}

	adminExec(t, adminURL, "alter role "+role+" password 'fake-iam-token-2'")
	minter.set("fake-iam-token-2")
	if got := len(minter.minted()); got != 1 {
		t.Fatalf("the minter minted %d tokens before the migration, want 1: the migration must run on the connection that signed in with the token since rotated", got)
	}

	err = s.migrate(ctx, fstest.MapFS{
		"migrations/0001_widen_held.up.sql": {Data: []byte("alter table guard_held add column wider integer")},
	})
	if err == nil {
		t.Fatal("migrate applied a migration whose lock another transaction held")
	}
	t.Logf("migrate gave up: %v", err)
	var lockTimeout *pgmigrate.LockTimeoutError
	switch {
	case !errors.As(err, &lockTimeout):
		t.Errorf("migrate gave up with %v; want a *pgmigrate.LockTimeoutError, Postgres cancelling it at the %s lock_timeout of the Store's Locking", err, s.locking.Timeout)
	case lockTimeout.Timeout != s.locking.Timeout:
		t.Errorf("migrate gave up under a lock_timeout of %s; want %s, the Timeout of the Store's Locking", lockTimeout.Timeout, s.locking.Timeout)
	}
	holderPID := strconv.FormatUint(uint64(holder.PgConn().PID()), 10)
	for _, want := range []string{"AccessExclusiveLock", "guard_held", "pid " + holderPID} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("migrate error = %q, want it to name %q: the lock watch did not sign in", err, want)
		}
	}
	if got := len(minter.minted()); got < 2 {
		t.Errorf("the minter minted %d tokens, want the lock watch to have minted its own", got)
	}
}
