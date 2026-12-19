package store

import (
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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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

// passwordRole uses the existing password-authenticated role fixture. A serving test gets only
// cipher_serving membership; a migration test gets the distinct LOGIN that can SET cipher_migrate.
// It returns the administrator URL separately and removes the LOGIN's password from databaseURL
// so only the token minter can supply it. Each fixture owns its database and isolated cluster.
func passwordRole(t *testing.T, password string, migration bool) (role, adminURL, databaseURL string) {
	t.Helper()
	fixture := preparedFixture(t)
	role = "serving_login"
	if migration {
		role = "migration_login"
	}
	adminURL = fixture.dsn
	changeRolePassword(t, adminURL, role, password)
	parsed, err := url.Parse(fixture.login(t, role))
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	parsed.User = url.User(role)
	return role, adminURL, parsed.String()
}

// endpointOf is the host:port pgx dials for databaseURL, which RDS signs a token for.
func endpointOf(t *testing.T, databaseURL string) string {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	return net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port)))
}

// TestOpenSignsEveryNewConnectionInWithAFreshlyMintedToken pins the IAM sign-in: with a token
// minter, every new pooled connection signs in with a token minted for it, for the URL's
// host:port and user, rather than one minted at startup, since an RDS token is good for 15
// minutes and a pool opens connections for as long as the broker runs. The role's password is
// the fake token, so a connection that brought anything else would be refused; and the same URL
// opened without the minter is refused, so the token is what signed in. That refusal is asked
// for first: a server that signs the role in without its password, as one whose pg_hba trusts
// the connection does, cannot tell the token from no password, and the test skips there, except
// on GitHub Actions, where it fails (testdb.SkipOutsideCI).
func TestOpenSignsEveryNewConnectionInWithAFreshlyMintedToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "fake-iam-token-1", false)
	if s, err := Open(ctx, databaseURL); err == nil {
		s.Pool.Close()
		testdb.SkipOutsideCI(t, "the test server signed the role %s in with no password (its pg_hba trusts the connection), so it cannot tell a minted token from no password: the test needs a server that asks the role for its password", role)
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
// the lock and its holder. The Store migrates under a 200 ms lock_timeout of its Locking, on the
// real clock, so the row waits out none of production's 5 s, and the watch, which reads every 8 ms
// (a 25th of the Timeout), still dials and reads within the wait; the error's Timeout says the
// bound was the Store's.
func TestMigrateLockWatchSignsInWithAFreshToken(t *testing.T) {
	ctx := context.Background()
	role, adminURL, databaseURL := passwordRole(t, "fake-iam-token-1", true)

	minter := &fakeMinter{token: "fake-iam-token-1"}
	migration, err := OpenPreparedMigrations(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatalf("Open with the token minter: %v", err)
	}
	t.Cleanup(migration.Close)
	s := migration.store
	s.locking = pgmigrate.Locking{Timeout: 200 * time.Millisecond}
	// The administrator creates the barrier table under its migration owner; only the runner
	// performs the ALTER whose lock timeout and fresh-token watch this test measures.
	adminExec(t, adminURL, "set role cipher_migrate; create table guard_held (id integer)")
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
	if got := len(minter.minted()); got != 2 {
		t.Fatalf("the minter minted %d tokens before the migration, want the preflight and execution sign-ins: the migration must reuse the execution connection signed in before the token rotated", got)
	}

	err = s.migrateAll(ctx, fstest.MapFS{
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
	if got := len(minter.minted()); got < 3 {
		t.Errorf("the minter minted %d tokens, want the two opener sign-ins and the lock watch's own fresh token", got)
	}
}
