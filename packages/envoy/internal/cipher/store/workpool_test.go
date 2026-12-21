package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// emptyServingStore keeps pool-only tests on a restricted LOGIN even though they need no tables.
// The role fixture owns setup; URL parameters configure only the Store under test.
func emptyServingStore(t *testing.T, params ...string) *Store {
	t.Helper()
	fixture := preparedFixture(t)
	server, err := url.Parse(fixture.login(t, "serving_login"))
	if err != nil {
		t.Fatal("the serving fixture URL does not parse")
	}
	raw := testdb.DatabaseURL(*server, strings.TrimPrefix(server.Path, "/"), params...)
	s, err := Open(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestWorkPoolReusesFourConnectionsAndKeepsRequestCapacity(t *testing.T) {
	ctx := context.Background()
	s := emptyServingStore(t, "pool_max_conns=6", "pool_min_conns=6", "pool_min_idle_conns=6")
	work, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	config := work.Config()
	if config.MaxConns != 4 || config.MinConns != 0 || config.MinIdleConns != 0 {
		t.Fatalf("work pool maximum/minimum/idle minimum = %d/%d/%d, want 4/0/0", config.MaxConns, config.MinConns, config.MinIdleConns)
	}
	var callers sync.WaitGroup
	for range 12 {
		callers.Go(func() {
			again, err := s.WorkPool(ctx)
			if err != nil || again != work {
				t.Errorf("concurrent WorkPool = %p, %v; want %p", again, err, work)
			}
		})
	}
	callers.Wait()
	held := make([]*pgxpool.Conn, 0, 4)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	pids := map[uint32]bool{}
	for range 4 {
		conn, err := work.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		pids[conn.Conn().PgConn().PID()] = true
		var timeout string
		if err := conn.QueryRow(ctx, "show idle_in_transaction_session_timeout").Scan(&timeout); err != nil || timeout != "30s" {
			t.Fatalf("work connection idle-in-transaction timeout = %q, %v; want 30s", timeout, err)
		}
	}
	if len(pids) != 4 || work.Stat().TotalConns() != 4 {
		t.Fatalf("held %d distinct backend pids, pool holds %d connections; want 4 each", len(pids), work.Stat().TotalConns())
	}
	requestCtx, cancelRequest := context.WithTimeout(ctx, time.Second)
	defer cancelRequest()
	var answer int
	if err := s.Pool.QueryRow(requestCtx, "select 42").Scan(&answer); err != nil || answer != 42 {
		t.Fatalf("request query with four work connections held = %d, %v", answer, err)
	}
	fifthCtx, cancelFifth := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelFifth()
	if conn, err := work.Acquire(fifthCtx); !errors.Is(err, context.DeadlineExceeded) {
		if conn != nil {
			conn.Release()
		}
		t.Fatalf("fifth work acquisition = %v, want deadline exceeded", err)
	}
	// ReadGrantLog must acquire work capacity even when request capacity is free.
	readCtx, cancelRead := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelRead()
	if _, err := ReadGrantLog(readCtx, s, GrantLogQuery{Limit: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("grant-log read with work saturated = %v, want deadline exceeded (no request fallback)", err)
	}
	for _, conn := range held {
		conn.Release()
	}
	held = nil
	s.Close()
	if _, err := work.Acquire(ctx); err == nil {
		t.Fatal("work pool still acquires after Store.Close")
	}
	if _, err := s.WorkPool(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("WorkPool after Close = %v, want ErrClosed", err)
	}
	s.Close()
}

func TestWorkPoolKeepsTheURLIdleTransactionOverride(t *testing.T) {
	s := emptyServingStore(t, "idle_in_transaction_session_timeout=91s")
	pool, err := s.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var timeout string
	if err := pool.QueryRow(context.Background(), "show idle_in_transaction_session_timeout").Scan(&timeout); err != nil || timeout != "91s" {
		t.Fatalf("work timeout = %q, %v; want URL override 91s", timeout, err)
	}
}

// TestWorkPoolSignsEachNewConnectionWithItsOwnToken holds the pool's four work connections, each
// signed in with a token minted for it (Open's and theirs make five mints), then makes them redial
// after the token moves on, as an RDS token's expiry moves it: the role's password and the stand-in
// minter's token change, and the first token is refused (28P01) over the work pool's own route.
// After a reset, two replacement work connections, held together so one backend cannot serve both,
// are new backends that each made a fresh mint and signed in by password, after the change, with
// the changed token. A pass logs those facts as one structured line (workPoolRedial). Only a server
// that asks for the password can refuse the first token: where pg_hba trusts the connection the
// test skips at the redial, except on GitHub Actions, where it fails (testdb.SkipOutsideCI).
func TestWorkPoolSignsEachNewConnectionWithItsOwnToken(t *testing.T) {
	ctx := context.Background()
	const firstToken = "work-pool-token"
	role, adminURL, databaseURL := passwordRole(t, firstToken, false)
	minter := &fakeMinter{token: firstToken}
	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	work, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := make([]*pgxpool.Conn, 0, 4)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range 4 {
		conn, err := work.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		var signedInAs string
		if err := conn.QueryRow(ctx, "select current_user").Scan(&signedInAs); err != nil || signedInAs != role {
			t.Fatalf("work connection signed in as %q, %v; want %s", signedInAs, err, role)
		}
	}
	calls := minter.minted()
	if len(calls) != 5 {
		t.Fatalf("minted %d tokens, want request Open's one and four work connections", len(calls))
	}
	want := mintCall{endpoint: endpointOf(t, databaseURL), user: role}
	for _, call := range calls {
		if call != want {
			t.Fatalf("minted for %+v, want %+v", call, want)
		}
	}

	const changedToken = "work-pool-token-2"
	changedAt := changeRolePassword(t, adminURL, role, changedToken)
	minter.set(changedToken)
	// The work pool's own route, bringing the first token and minting none: its refusal is the
	// password's, and every mint stays the pool's own.
	route := work.Config().ConnConfig.Copy()
	route.Password = firstToken
	var redial workPoolRedial
	if conn, err := pgx.ConnectConfig(ctx, route); err == nil {
		conn.Close(ctx)
		testdb.SkipOutsideCI(t, "the test server signed role %s in with the first token after its password changed (its pg_hba trusts the connection), so it cannot prove the work redial signed in with the changed token", role)
	} else if !refusedPassword(err) {
		t.Fatalf("the first token over the work pool's route after the password change = %v, want SQLSTATE 28P01", err)
	} else {
		var pgErr *pgconn.PgError
		errors.As(err, &pgErr)
		redial.OldTokenRefusal = pgErr.Code
	}
	first := map[uint32]bool{}
	for _, conn := range held {
		first[conn.Conn().PgConn().PID()] = true
		redial.FirstBackends = append(redial.FirstBackends, conn.Conn().PgConn().PID())
	}
	// Reset closes every work connection, each held one as it is released, as the end of its
	// lifetime or a lost server would: the acquisitions below must redial.
	work.Reset()
	for _, conn := range held {
		conn.Release()
	}
	held = held[:0]
	replacement := map[uint32]bool{}
	for i := 1; i <= 2; i++ {
		minted := len(minter.minted())
		conn, err := work.Acquire(ctx)
		if refusedPassword(err) {
			t.Fatalf("replacement work connection %d: sign-in refused after the token change (SQLSTATE 28P01), want it signed in with the changed token: %v", i, err)
		} else if err != nil {
			t.Fatalf("replacement work connection %d: %v", i, err)
		}
		held = append(held, conn)
		if calls := minter.minted(); len(calls) != minted+1 || calls[minted] != want {
			t.Fatalf("replacement work connection %d minted %+v, want one fresh token for %+v", i, calls[minted:], want)
		}
		var pid uint32
		var signedInAs, authenticated string
		var startedAfter bool
		if err := conn.QueryRow(ctx, "select pid, current_user, coalesce(system_user, ''), backend_start > $1 from pg_stat_activity where pid = pg_backend_pid()", changedAt).Scan(&pid, &signedInAs, &authenticated, &startedAfter); err != nil {
			t.Fatalf("read replacement work connection %d's backend: %v", i, err)
		}
		method, identity, _ := strings.Cut(authenticated, ":")
		switch {
		case pid != conn.Conn().PgConn().PID() || first[pid] || replacement[pid]:
			t.Fatalf("replacement work connection %d is backend %d; want a new one (first %v, replacements %v)", i, pid, first, replacement)
		case !startedAfter:
			t.Fatalf("replacement work connection %d is backend %d, which started before the password change", i, pid)
		case signedInAs != role || identity != role || (method != "scram-sha-256" && method != "md5" && method != "password"):
			t.Fatalf("replacement work connection %d signed in as %q, authenticated as %q; want %s by password", i, signedInAs, authenticated, role)
		}
		replacement[pid] = true
		redial.Replacements = append(redial.Replacements, workPoolRedialReplacement{Backend: pid, StartedAfterChange: startedAfter, FreshMints: len(minter.minted()) - minted, SignIn: method})
	}
	if calls = minter.minted(); len(calls) != 7 {
		t.Fatalf("minted %d tokens after the redial, want the first five and one for each replacement", len(calls))
	}
	observation, err := json.Marshal(redial)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s%s", workPoolRedialObservation, observation)
}

// workPoolRedialObservation starts the one line TestWorkPoolSignsEachNewConnectionWithItsOwnToken
// logs once its redial passed. cmd/cipherd's maintenance audit finds that line by this text and
// keeps it (readRedialObservation), and keeps no other output of the test.
const workPoolRedialObservation = "work-pool redial observation: "

// workPoolRedial is that line's JSON: the first work backends' process ids, the SQLSTATE that
// refused the first token, and for each replacement its backend, whether it started after the
// password change, its fresh mints and its sign-in method. It holds no token, password or role.
type workPoolRedial struct {
	FirstBackends   []uint32                    `json:"first_backends"`
	OldTokenRefusal string                      `json:"old_token_refusal"`
	Replacements    []workPoolRedialReplacement `json:"replacements"`
}

type workPoolRedialReplacement struct {
	Backend            uint32 `json:"backend"`
	StartedAfterChange bool   `json:"started_after_change"`
	FreshMints         int    `json:"fresh_mints"`
	SignIn             string `json:"sign_in"`
}

// Authentication needs a rejecting control. A trust-configured development
// server still exercises the mint hook above, but cannot prove the password was
// necessary; CI's password-authenticated server must run this assertion.
func TestWorkPoolCannotConnectWithoutItsMintedToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "work-pool-auth-token", false)
	if s, err := Open(ctx, databaseURL); err == nil {
		s.Close()
		testdb.SkipOutsideCI(t, "the test server trusts role %s with no password, so it cannot prove token authentication", role)
	} else if !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("connection without a token = %v, want password authentication refusal", err)
	}
	minter := &fakeMinter{token: "work-pool-auth-token"}
	s, err := Open(ctx, databaseURL, WithTokenMinter(minter.mint))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pool, err := s.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("work connection with its minted password: %v", err)
	}
}

// refusedPassword reports whether err is Postgres refusing the password a connection brought
// (invalid_password, SQLSTATE 28P01).
func refusedPassword(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "28P01"
}

// changeRolePassword sets role's password to password over a connection of the server's own login,
// as a token's expiry moves on the token a sign-in needs, and returns the server's clock once the
// change is committed. The role is quoted as an identifier, and the server quotes the password from
// a bound value, so no statement or error this test prints holds the password.
func changeRolePassword(t *testing.T, adminURL, role, password string) time.Time {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	defer admin.Close(ctx)
	var statement string
	if err := admin.QueryRow(ctx, "select format('alter role %s password %L', $1::text, $2::text)", pgx.Identifier{role}.Sanitize(), password).Scan(&statement); err != nil {
		t.Fatalf("quote the password change of role %s: %v", role, err)
	}
	if _, err := admin.Exec(ctx, statement); err != nil {
		t.Fatalf("change the password of role %s: %v", role, err)
	}
	var changedAt time.Time
	if err := admin.QueryRow(ctx, "select clock_timestamp()").Scan(&changedAt); err != nil {
		t.Fatalf("read the server's clock after the password change: %v", err)
	}
	return changedAt
}

func TestWorkPoolConnectionFailureNeverUsesTheRequestPool(t *testing.T) {
	ctx := context.Background()
	fail := errors.New("work sign-in refused")
	// Open a request connection first, then make only new connections fail.
	var refuse atomic.Bool
	fixture := preparedFixture(t)
	s, err := Open(ctx, fixture.login(t, "serving_login"), func(config *pgxpool.Config) {
		config.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
			if refuse.Load() {
				return fail
			}
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	refuse.Store(true)
	if _, err := ReadGrantLog(ctx, s, GrantLogQuery{Limit: 1}); !errors.Is(err, fail) {
		t.Fatalf("grant-log sign-in failure = %v, want original work error", err)
	}
	if err := s.Pool.Ping(ctx); err != nil {
		t.Fatalf("existing request connection after work failure: %v", err)
	}
}
