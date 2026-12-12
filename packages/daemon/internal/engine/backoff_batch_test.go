package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type backoffTrace struct{ updates atomic.Int32 }

func (r *backoffTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(strings.ToLower(q.SQL), "update messages set attempts") {
		r.updates.Add(1)
	}
	return ctx
}
func (*backoffTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A round with twelve failing keys writes their backoff in one transaction, after the deliveries,
// instead of starting twelve further transactions concurrently.
func TestFailingMessagesShareOneBackoffWritePerRound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.Clone(t, "legion_engine_backoff")
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Pool().Exec(ctx, `insert into messages (project, key, kind, payload) select 'p', 'tree/' || i, 'fail', '{}' from generate_series(1, 12) i`); err != nil {
		t.Fatal(err)
	}
	trace := &backoffTrace{}
	pool, err := pg.Open(ctx, dsn, pg.WithTracer(trace))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e := newEngine(t, engine.Config{Pool: pool, Project: "p", Messages: []engine.MessageHandler{{
		Kind: "fail", Owner: "test", Handle: func(context.Context, pg.Tx, engine.Key, []byte) error { return errors.New("planted delivery failure") },
	}}})
	stop := pump(t, e)
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "all failed messages get their backoff", func() bool {
		return count(t, st, `select count(*) from messages where attempts = 1 and due_at > now()`) == 12
	})
	stop()
	if got := trace.updates.Load(); got != 1 {
		t.Fatalf("one failed round made %d backoff writes, want one", got)
	}
}
