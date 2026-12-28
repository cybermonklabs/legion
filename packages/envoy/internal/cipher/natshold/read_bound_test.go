package natshold_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

type acquireDeadlines struct {
	ends    []time.Time
	bounded bool
}

func (a *acquireDeadlines) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	end, bounded := ctx.Deadline()
	a.ends, a.bounded = append(a.ends, end), bounded
	return ctx
}

func (*acquireDeadlines) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func (*acquireDeadlines) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*acquireDeadlines) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestEachHoldReadAsksItsPoolWithinHalfASecond(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("postgres://nobody@" + testport.Refused(t) + "/none?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	asked := &acquireDeadlines{}
	config.ConnConfig.Tracer = asked
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for read := 1; read <= 2; read++ {
		earliest := time.Now().Add(500 * time.Millisecond)
		if _, _, err := natshold.Read(t.Context(), pool, "public"); err == nil {
			t.Fatal("a read of a Postgres that does not listen answered no error")
		}
		latest := time.Now().Add(500 * time.Millisecond)
		if len(asked.ends) != read {
			t.Fatalf("%d reads of the hold, each after a failed one, asked the pool %d times", read, len(asked.ends))
		}
		if end := asked.ends[read-1]; !asked.bounded || end.Before(earliest) || end.After(latest) {
			t.Fatalf("read %d asked the pool until %v (bounded %t), want 500ms after its start", read, end, asked.bounded)
		}
	}
}
