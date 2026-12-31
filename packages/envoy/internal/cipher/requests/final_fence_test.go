package requests

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

const releaseFenceStart = "select set_config('lock_timeout', '10ms', true)"

const releaseLateText = "broker: a release committed its grant.used row after the moment its checks held to and hands nothing over"

type fenceTracer struct {
	next  pgx.QueryTracer
	start func(conn *pgx.Conn, sql string)
	end   func(conn *pgx.Conn, tag pgconn.CommandTag, err error)
}

func (f *fenceTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if f.start != nil {
		f.start(conn, data.SQL)
	}
	if f.next != nil {
		return f.next.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (f *fenceTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if f.next != nil {
		f.next.TraceQueryEnd(ctx, conn, data)
	}
	if f.end != nil {
		f.end(conn, data.CommandTag, data.Err)
	}
}

func traceFence(t *testing.T, m *Machine, tracer *fenceTracer) *pgxpool.Pool {
	t.Helper()
	plain := m.Store.Pool
	config := plain.Config()
	tracer.next = config.ConnConfig.Tracer
	config.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	m.Store.Pool = traced
	t.Cleanup(func() {
		m.Store.Pool = plain
		if traced.Stat().AcquiredConns() == 0 {
			traced.Close()
		}
	})
	return plain
}

func grantUsedIDs(ctx context.Context, q *pgxpool.Pool, grant string) ([]int64, error) {
	rows, err := q.Query(ctx, `select id from audit where kind='grant.used' and grant_id=$1 order by id`, grant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func requireGrantUsedIDs(t *testing.T, q *pgxpool.Pool, grant string) []int64 {
	t.Helper()
	used, err := grantUsedIDs(t.Context(), q, grant)
	if err != nil {
		t.Fatalf("read the grant.used rows: %v", err)
	}
	return used
}

func newFenceScene(t *testing.T) (*legacyTokenScene, *atomic.Bool) {
	t.Helper()
	minted := new(atomic.Bool)
	s := newLegacyTokenScene(t, func(n int32) {
		if n == 1 {
			minted.Store(true)
		}
	})
	return s, minted
}

func requireDelivered(t *testing.T, got legacyTokenAnswer, plain *pgxpool.Pool, grant string) {
	t.Helper()
	if got.err != nil || got.release.Values["GCP_FIRST"] != "minted-1" {
		t.Fatalf("the release answered %v with %d values; want the minted value", got.err, len(got.release.Values))
	}
	if used := requireGrantUsedIDs(t, plain, grant); len(used) != 1 {
		t.Fatalf("the release wrote %d grant.used rows; want one", len(used))
	}
}

func requireRefused(t *testing.T, s *legacyTokenScene, got legacyTokenAnswer, plain *pgxpool.Pool, want error) {
	t.Helper()
	s.m.WaitGiveBacks()
	if !errors.Is(got.err, want) || len(got.release.Values) != 0 {
		t.Fatalf("the release answered %v with %d values; want %v and no value", got.err, len(got.release.Values), want)
	}
	if used := requireGrantUsedIDs(t, plain, s.grant); len(used) != 0 {
		t.Fatalf("the refused release wrote %d grant.used rows; want none", len(used))
	}
	if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 {
		t.Fatalf("the refused release gave back %d values (%d unexpected); want its one mint given back", s.givenBack.Load(), s.wrongGiveBack.Load())
	}
}

// TestAReleaseChecksItsRecipientAgainAfterItsGrantIsWrittenBeforeItsFence: a legacy Pod's release
// whose grant's row another transaction writes in place, changing no value, and commits as the
// release's fence transaction begins, after its last check of the recipient. The fence must see
// that the row moved and send the release back to check the recipient again before any grant.used
// row commits: some read of the Pod must follow the write while the grant has no grant.used row.
// The release then hands its value over with one grant.used row.
func TestAReleaseChecksItsRecipientAgainAfterItsGrantIsWrittenBeforeItsFence(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	var armed, written, checkedAfter atomic.Bool
	var plain *pgxpool.Pool
	plain = traceFence(t, s.m, &fenceTracer{start: func(_ *pgx.Conn, sql string) {
		if !strings.HasPrefix(sql, releaseFenceStart) || !armed.CompareAndSwap(false, true) {
			return
		}
		if _, err := plain.Exec(context.Background(), `update grants set expires_at = expires_at where id=$1`, s.grant); err != nil {
			t.Errorf("write the grant's row in place: %v", err)
			return
		}
		written.Store(true)
	}})
	read := func() {
		if !written.Load() {
			return
		}
		used, err := grantUsedIDs(context.Background(), plain, s.grant)
		if err != nil {
			t.Errorf("read the grant.used rows at a read of the Pod: %v", err)
			return
		}
		if len(used) == 0 {
			checkedAfter.Store(true)
		}
	}
	s.afterRead.Store(&read)
	got := testwait.Receive(t, "the release whose grant was written as its fence began", s.release(t))
	if !written.Load() {
		t.Fatalf("the release answered %v without beginning a fence; want it to reach its fence", got.err)
	}
	if !checkedAfter.Load() {
		t.Fatal("no read of the Pod followed the write of the grant's row while the grant had no grant.used row; want the fence to send the release back to check its recipient again")
	}
	requireDelivered(t, got, plain, s.grant)
}
