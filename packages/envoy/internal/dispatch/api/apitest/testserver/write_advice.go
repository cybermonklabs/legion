//go:build testhooks

package testserver

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type AdviceLimitProbe struct {
	Read    string
	last    sync.Map
	started atomic.Int64
}

func (p *AdviceLimitProbe) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	last, _ := p.last.Swap(conn, data.SQL)
	if last == store.StatementTimeoutSetting(core.AdviceBoundForTest) && strings.Contains(data.SQL, p.Read) {
		p.started.Add(1)
	}
	return ctx
}

func (*AdviceLimitProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *AdviceLimitProbe) RequireLimitedRead(t *testing.T) {
	t.Helper()
	if started := p.started.Load(); started != 1 {
		t.Fatalf("%d reads with %q started under the server's limit of %s, want 1", started, p.Read, core.AdviceBoundForTest)
	}
}

func NewFailingAdviceHandler(t *testing.T, query string, suggestionTimeout time.Duration) (http.Handler, *store.Store) {
	t.Helper()
	return newFailingAdviceHandlerLoggingTo(t, query, suggestionTimeout, nil)
}

func newFailingAdviceHandlerLoggingTo(t *testing.T, query string, suggestionTimeout time.Duration, logger *slog.Logger) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{
		Clock: clocktest.Held(), Settle: apitest.PastTheRun, Logger: logger,
	})
	(*api.ServerSuggestionTimeoutForTest(served)) = suggestionTimeout

	const lockKey int64 = 0x616476696365
	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin advice lock transaction: %v", err)
	}
	release := sync.OnceFunc(func() {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Errorf("release advice lock: %v", err)
		}
	})
	testcleanup.Add(t, release)
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey); err != nil {
		t.Fatalf("hold advice lock: %v", err)
	}
	stopRelease := context.AfterFunc(ctx, release)
	testcleanup.Add(t, func() { stopRelease() })

	var reached atomic.Bool
	testcleanup.Add(t, func() {
		if !reached.Load() {
			t.Errorf("the %s advice read never reached the held lock", query)
		}
	})
	(*api.ServerAdviceQueryHookForTest(served)) = func(ctx context.Context, tx pgx.Tx, got string) error {
		if got != query {
			return nil
		}
		_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", lockKey)
		reached.Store(true)
		state := store.ReadSQLState(err)
		if !state.Is(pgerrcode.QueryCanceled) || state.PgError().Message != "canceling statement due to statement timeout" {
			t.Errorf("the %s advice read did not hit statement_timeout at the held lock: %v", query, err)
		}
		return err
	}
	return handler, database
}
