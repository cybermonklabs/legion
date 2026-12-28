package store

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type mintCall struct{ endpoint, user string }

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
		t.Fatal("the test database's URL does not parse")
	}
	parsed.User = url.User(role)
	return role, adminURL, parsed.String()
}

func endpointOf(t *testing.T, databaseURL string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	return net.JoinHostPort(parsed.Hostname(), cmp.Or(parsed.Port(), "5432"))
}

func TestOpenSignsEveryNewConnectionInWithAFreshlyMintedToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "fake-iam-token-1")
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

func TestMigrateLockWatchSignsInWithAFreshToken(t *testing.T) {
	ctx := testwait.Context(t)
	role, adminURL, databaseURL := passwordRole(t, "fake-iam-token-1")

	minter := &fakeMinter{token: "fake-iam-token-1"}
	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatalf("Open with the token minter: %v", err)
	}
	t.Cleanup(s.Pool.Close)
	fake := clocktest.New(time.Unix(0, 0))
	const retryBudget = time.Second
	s.locking = pgmigrate.Locking{Timeout: 2 * time.Second, RetryBudget: retryBudget, Clock: fake, Deadline: testDeadline(t)}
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

	cut := fake.Now().Add(retryBudget)
	done := make(chan error, 1)
	go func() {
		done <- s.migrate(ctx, fstest.MapFS{
			"migrations/0001_widen_held.up.sql": {Data: []byte("alter table guard_held add column wider integer")},
		})
	}()
	holderPID := holder.PgConn().PID()
	awaitMigrationWait(t, ctx, held, done)
	fake.AwaitArmedAt(t, "the lock watch's budget cut", cut)
	fake.Set(cut)

	err = testwait.Receive(t, "the watch to cancel the held migration", done)
	var lockTimeout *pgmigrate.LockTimeoutError
	if !errors.As(err, &lockTimeout) || !lockTimeout.RunDeadline {
		t.Fatalf("migrate = %v, want the lock watch's cancellation after the run's retry budget", err)
	}
	wait := lockTimeout.Wait
	if wait == nil || wait.Mode != "AccessExclusiveLock" || wait.Object != "guard_held" ||
		!slices.ContainsFunc(wait.Holders, func(h pgmigrate.Session) bool { return h.PID == holderPID }) {
		t.Errorf("watch read %+v, want the exclusive lock on guard_held held by backend %d", wait, holderPID)
	}
	if got := len(minter.minted()); got < 2 {
		t.Errorf("the minter minted %d tokens, want the lock watch to have minted its own", got)
	}
}
