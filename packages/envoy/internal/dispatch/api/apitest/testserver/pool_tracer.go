//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// PoolTracer is a TestServerOptions.Tracer that says of each statement which pool sent it, and whether the handler of a route
// that HandlersOf mounted asked for it.
type PoolTracer struct {
	mu   sync.Mutex
	sent []PoolStatement
}

// PoolStatement is one statement with its white space folded.
type PoolStatement struct {
	SQL                   string
	OnRequests, InHandler bool
}

type inHandlerKey struct{}

func (tracer *PoolTracer) record(ctx context.Context, conn *pgx.Conn, sql string) {
	statement := PoolStatement{
		SQL:        strings.Join(strings.Fields(sql), " "),
		OnRequests: conn.Config().RuntimeParams["role"] == store.RequestRole,
		InHandler:  ctx.Value(inHandlerKey{}) != nil,
	}
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	tracer.sent = append(tracer.sent, statement)
}

func (tracer *PoolTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tracer.record(ctx, conn, data.SQL)
	return ctx
}

func (tracer *PoolTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tracer *PoolTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (tracer *PoolTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	tracer.record(ctx, conn, data.SQL)
}

func (tracer *PoolTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// Take answers the statements since the last Take.
func (tracer *PoolTracer) Take() []PoolStatement {
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	sent := tracer.sent
	tracer.sent = nil
	return sent
}

// RequireHandlersOnRequests takes the statements since the last Take, and fails t for each one that a handler sent on the
// server's own pool, but for those of its request's key.
func (tracer *PoolTracer) RequireHandlersOnRequests(t *testing.T, when string) {
	t.Helper()
	for _, statement := range tracer.Take() {
		if statement.InHandler && !statement.OnRequests && !strings.Contains(statement.SQL, "request_keys") {
			t.Errorf("%s, a handler sent this on the server's own pool: %.200s", when, statement.SQL)
		}
	}
}

// HandlersOf mounts the named routes of served, each behind its own layers, so that the tracer knows what their handlers send.
// Each transaction on the request pool reports its role to the RequestRoles that roles answers when the request comes.
func (tracer *PoolTracer) HandlersOf(t *testing.T, served *api.ServerForTest, roles func() *storetest.RequestRoles, names ...string) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	watched, mounted := watchedRoutes{mux, roles}, 0
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		if !slices.Contains(names, name) {
			continue
		}
		handler := route.Handler
		watched.HandleFunc(name, api.ServerRouteHandlerForTest(served, RunningInstead(route, func(w http.ResponseWriter, r *http.Request) {
			handler(w, r.WithContext(context.WithValue(r.Context(), inHandlerKey{}, true)))
		})))
		mounted++
	}
	if mounted != len(names) {
		t.Fatalf("mounted %d of the routes %v", mounted, names)
	}
	return mux
}
