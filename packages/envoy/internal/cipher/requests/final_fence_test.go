package requests

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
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

// TestAReleaseWhoseCommitAnswersPastItsBoundHandsNothingOver: a legacy Pod's release whose broker
// clock moves 11 seconds forward while the COMMIT of its grant.used row is on its way, as a stalled
// disk or standby would hold it, so the COMMIT answers after the 10 seconds its last check of the
// recipient may be trusted for. The committed row stands, but the release must hand nothing over:
// it refuses with podperson.ErrClusterUnavailable, gives back what it minted, logs no released
// line, and logs the late line at ERROR naming the committed row's id.
func TestAReleaseWhoseCommitAnswersPastItsBoundHandsNothingOver(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	s.m.Clock = s.fixed
	var writer atomic.Uint32
	var stalled atomic.Bool
	plain := traceFence(t, s.m, &fenceTracer{start: func(conn *pgx.Conn, sql string) {
		pid := conn.PgConn().PID()
		switch {
		case strings.HasPrefix(sql, "insert into audit") && strings.Contains(sql, "'grant.used'"):
			writer.Store(pid)
		case sql == "commit" && pid == writer.Load() && stalled.CompareAndSwap(false, true):
			s.fixed.Advance(11 * time.Second)
		}
	}})
	got := testwait.Receive(t, "the release whose commit answered past its bound", s.release(t))
	s.m.WaitGiveBacks()
	if !errors.Is(got.err, podperson.ErrClusterUnavailable) || len(got.release.Values) != 0 {
		t.Fatalf("the release answered %v with %d values; want podperson.ErrClusterUnavailable and no value", got.err, len(got.release.Values))
	}
	used := requireGrantUsedIDs(t, plain, s.grant)
	if len(used) != 1 {
		t.Fatalf("the release left %d grant.used rows; want the one its commit wrote", len(used))
	}
	if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 {
		t.Fatalf("the release gave back %d values (%d unexpected); want its one mint given back", s.givenBack.Load(), s.wrongGiveBack.Load())
	}
	if released := releasedRecords(t, s.capture); len(released) != 0 {
		t.Fatalf("the release logged %d released lines; want none", len(released))
	}
	late := loggedLines(t, s.capture, releaseLateText)
	if len(late) != 1 || late[0].level != slog.LevelError || late[0].attrs["audit_id"] != used[0] {
		t.Fatalf("the log holds %d late lines %+v; want one at ERROR naming grant.used row %d", len(late), late, used[0])
	}
}
