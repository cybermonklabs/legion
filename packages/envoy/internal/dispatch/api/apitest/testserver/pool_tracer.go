//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

type callsKey struct{}

func countCall(ctx context.Context) {
	if calls, counted := ctx.Value(callsKey{}).(*atomic.Int64); counted {
		calls.Add(1)
	}
}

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
	countCall(ctx)
	tracer.record(ctx, conn, data.SQL)
	return ctx
}

func (tracer *PoolTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tracer *PoolTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	countCall(ctx)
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
// server's own pool.
func (tracer *PoolTracer) RequireHandlersOnRequests(t *testing.T, when string) {
	t.Helper()
	for _, statement := range tracer.Take() {
		if statement.InHandler && !statement.OnRequests {
			t.Errorf("%s, a handler sent this on the server's own pool: %.200s", when, statement.SQL)
		}
	}
}

// BothForms answers the route name of served twice: with its statements on the server's own pool, and on the request pool. served
// has to have two pools. On a server whose request pool is its own, no step as the tables' owner changes the role, and a count of
// the calls misses them.
func BothForms(t *testing.T, served *api.ServerForTest, name string) (own, onRequests http.Handler) {
	t.Helper()
	if served.Deps.Requests == nil || served.Deps.Requests.Pool == served.Deps.Store.Pool {
		t.Fatal("the server has one pool for both: give it BesideRequests")
	}
	routes := api.ServerRoutesForTest(served)
	at := slices.IndexFunc(routes, func(route core.ApiRoute) bool { return route.Method+" "+route.Pattern == name })
	if at < 0 {
		t.Fatalf("no route %s", name)
	}
	mount := func(moved bool) http.Handler {
		route := routes[at]
		route.OnRequestPool = moved
		mux := http.NewServeMux()
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
		return mux
	}
	return mount(false), mount(true)
}

// CallsOf answers request by handler, and how many round trips to the database it took, on both pools.
func (tracer *PoolTracer) CallsOf(handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, int64) {
	var calls atomic.Int64
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request.WithContext(context.WithValue(request.Context(), callsKey{}, &calls)))
	return answer, calls.Load()
}

// RequireOneCallMoreAtMost fails t where route takes two calls or more above own, its count on the server's own pool.
func RequireOneCallMoreAtMost(t *testing.T, route string, own, onRequests int64) {
	t.Helper()
	t.Logf("%s takes %d calls on the server's own pool and %d on the request pool", route, own, onRequests)
	if own == 0 || onRequests > own+1 {
		t.Errorf("%s takes %d calls on the request pool and %d on the server's own, want one more at most", route, onRequests, own)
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
