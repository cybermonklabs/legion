package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestWorkPoolReusesFourConnectionsAndKeepsRequestCapacity(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t, "pool_max_conns=6", "pool_min_conns=6", "pool_min_idle_conns=6")
	t.Cleanup(s.Close)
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
	s := emptySchemaStore(t, "idle_in_transaction_session_timeout=91s")
	t.Cleanup(s.Close)
	pool, err := s.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var timeout string
	if err := pool.QueryRow(context.Background(), "show idle_in_transaction_session_timeout").Scan(&timeout); err != nil || timeout != "91s" {
		t.Fatalf("work timeout = %q, %v; want URL override 91s", timeout, err)
	}
}

func TestWorkPoolSignsEachNewConnectionWithItsOwnToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "work-pool-token")
	minter := &fakeMinter{token: "work-pool-token"}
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
}

// Authentication needs a rejecting control. A trust-configured development
// server still exercises the mint hook above, but cannot prove the password was
// necessary; CI's password-authenticated server must run this assertion.
func TestWorkPoolCannotConnectWithoutItsMintedToken(t *testing.T) {
	ctx := context.Background()
	role, _, databaseURL := passwordRole(t, "work-pool-auth-token")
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

func TestWorkPoolConnectionFailureNeverUsesTheRequestPool(t *testing.T) {
	ctx := context.Background()
	fail := errors.New("work sign-in refused")
	// Open a request connection first, then make only new connections fail.
	var refuse atomic.Bool
	s, err := Open(ctx, testDatabaseURL(t), func(config *pgxpool.Config) {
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
