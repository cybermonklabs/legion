package logindb_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pathPool(t *testing.T, login *logindb.Database, size int) *pgxpool.Pool {
	t.Helper()
	pool, err := login.OpenPool("the paths", size, sessionpath.Store{Schema: login.Schema}.PrepareAdmit)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func openAll(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(ctx)
		require.NoError(t, err, "a pool of %d connections did not open them all", pool.Config().MaxConns)
		defer conn.Release()
	}
}

func signIn(t *testing.T, login *logindb.Database, pool *pgxpool.Pool, session string) {
	t.Helper()
	paths := sessionpath.Store{Pool: pool, Schema: login.Schema}
	admitted, refused, err := paths.Admit(t.Context(), sessionpath.Rules{}, sessionpath.Login{Session: session})
	require.NoError(t, err)
	require.Nil(t, refused)
	require.Equal(t, sessionpath.Legacy, admitted.Path)
}

type trips struct {
	mu      sync.Mutex
	count   int
	waiting bool
}

func (r *trips) sent([]byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.waiting {
		r.count++
	}
	r.waiting = true
	return true
}

func (r *trips) answered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting = false
}

func (r *trips) soFar() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func TestASignInTakesOneTripForEachStatement(t *testing.T) {
	t.Parallel()
	var made trips
	address, _ := relayed(t, storetest.URL(t), func() func([]byte) bool { return made.sent }, made.answered)
	login := open(t, address)
	unused := func() *pgxpool.Pool {
		t.Helper()
		pool := pathPool(t, login, 1)
		openAll(t, pool)
		testwait.Pause(1100 * time.Millisecond)
		return pool
	}
	requireTrips := func(what string, pool *pgxpool.Pool, session string, want int) {
		t.Helper()
		before := made.soFar()
		signIn(t, login, pool, session)
		require.Equal(t, want, made.soFar()-before, "the trips to the database of %s", what)
	}
	pool := unused()
	for n := range 10 {
		requireTrips(fmt.Sprintf("first sign-in %d on a connection", n+1), pool, fmt.Sprintf("ses_%d", n), 3)
	}
	requireTrips("a sign-in with a stored path on a connection that nobody used", unused(), "ses_0", 1)
}

func TestASignInPassesOverTheConnectionsThatTheServerEnded(t *testing.T) {
	t.Parallel()
	login := open(t, storetest.URL(t))
	pool := pathPool(t, login, 2)
	openAll(t, pool)
	testwait.Pause(1100 * time.Millisecond)
	var ended int
	require.NoError(t, login.Pool.QueryRow(t.Context(), `select count(*) filter (where pg_terminate_backend(pid, 10000))
		from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`).Scan(&ended))
	require.Equal(t, 2, ended, "the connections that the server ended")
	signIn(t, login, pool, "ses_after_the_end")
}

func TestAPoolOpensAllItsConnectionsAtTheStart(t *testing.T) {
	t.Parallel()
	pool := pathPool(t, open(t, storetest.URL(t)), 3)
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "a pool that nobody used to open its 3 connections", func() bool {
		return pool.Stat().IdleConns() == 3
	})
}

func TestAPoolKeepsAConnectionFromBeforeTheTablesAreMade(t *testing.T) {
	t.Parallel()
	login := open(t, storetest.DatabaseURL(t))
	pool := pathPool(t, login, 3)
	openAll(t, pool)
	require.NoError(t, login.Migrate(t.Context()))
	signIn(t, login, pool, "ses_after")
	require.EqualValues(t, 3, pool.Stat().NewConnsCount(), "the connections that the pool opened")
}

func TestAConnectionThatGoesSilentAtItsStartLeavesThePool(t *testing.T) {
	t.Parallel()
	address, silent, _ := silentFrom(t, storetest.URL(t), "session_paths")
	login := open(t, address)
	pool := pathPool(t, login, 1)
	testwait.Receive(t, "the pool's connection to go silent", silent)
	openAll(t, pool)
	signIn(t, login, pool, "ses_after")
}
