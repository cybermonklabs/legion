package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

func allIdle(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}
}

func TestAfterABreakEachUseOfAnotherPoolGetsALiveConnection(t *testing.T) {
	address := testDatabaseURL(t)
	s, err := Open(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	short, err := s.ForShortReads()
	if err != nil {
		t.Fatal(err)
	}
	outside, err := New(t.Context(), DSNSetting, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(outside.Close)
	allIdle(t, short)
	// A request has this one while it is cut. An idle one could be checked by its age alone.
	used, err := short.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer used.Release()
	allIdle(t, s.Pool)

	const others = ` from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`
	var cut int32
	if err := outside.Pool.QueryRow(t.Context(), `select count(*) filter (where pg_terminate_backend(pid))`+others).Scan(&cut); err != nil ||
		cut != short.Config().MaxConns+s.Pool.Config().MaxConns {
		t.Fatalf("PostgreSQL ends %d connections (%v), want each of both pools", cut, err)
	}
	testwait.Eventually(t, "PostgreSQL to end the connections", func() bool {
		var left int
		return outside.Pool.QueryRow(t.Context(), `select count(*)`+others).Scan(&left) == nil && left == 0
	})
	err = used.QueryRow(t.Context(), `select 1`).Scan(new(int))
	used.Release()
	if err == nil {
		t.Fatal("a read over a connection that PostgreSQL ended has an answer")
	}
	testwait.Eventually(t, "the broken connection to leave its pool", func() bool { return short.Stat().TotalConns() < short.Config().MaxConns })
	for use := range s.Pool.Config().MaxConns {
		conn, err := s.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if err := conn.QueryRow(t.Context(), `select 1`).Scan(new(int)); err != nil {
			t.Errorf("use %d of the shared pool after another pool's connection broke: %v", use+1, err)
		}
	}
}

func TestACallerThatLeavesHasNoOtherConnectionChecked(t *testing.T) {
	s, err := Open(t.Context(), testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	opened := s.Pool.Stat().TotalConns()
	ctx, leave := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer leave()
	if _, err := s.Pool.Exec(ctx, `select pg_sleep(60)`); err == nil {
		t.Fatal("the caller left, and has an answer")
	}
	testwait.Eventually(t, "the caller's connection to leave the pool", func() bool { return s.Pool.Stat().TotalConns() < opened })
	if s.Pool.Config().ShouldPing(t.Context(), pgxpool.ShouldPingParams{IdleDuration: idleCheck}) {
		t.Error("a connection that is older than the end of another one's caller is checked before its next use")
	}
}
