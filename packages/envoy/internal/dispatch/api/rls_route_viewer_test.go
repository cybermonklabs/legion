package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type routeViewerCensusKey struct{}
type routeViewerBeginKey struct{}

type routeViewerCensus struct {
	mu        sync.Mutex
	ordinary  storetest.StatementRecorder
	snapshots []*storetest.StatementRecorder
	active    map[*pgx.Conn]*storetest.StatementRecorder
}

func (c *routeViewerCensus) recorder(conn *pgx.Conn) *storetest.StatementRecorder {
	c.mu.Lock()
	defer c.mu.Unlock()
	if snapshot := c.active[conn]; snapshot != nil {
		return snapshot
	}
	return &c.ordinary
}

func (c *routeViewerCensus) open(conn *pgx.Conn) {
	snapshot := &storetest.StatementRecorder{}
	if c.active == nil {
		c.active = make(map[*pgx.Conn]*storetest.StatementRecorder)
	}
	c.active[conn] = snapshot
	c.snapshots = append(c.snapshots, snapshot)
}

func (c *routeViewerCensus) resolutions() (int, []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	snapshots := make([]int, len(c.snapshots))
	for index, snapshot := range c.snapshots {
		snapshots[index] = len(snapshot.Statements())
	}
	return len(c.ordinary.Statements()), snapshots
}

type routeViewerTracer struct{}

func (routeViewerTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	census, counted := ctx.Value(routeViewerCensusKey{}).(*routeViewerCensus)
	if !counted {
		return ctx
	}
	if isViewerResolve(data.SQL) {
		census.recorder(conn).TraceQueryStart(ctx, conn, data)
	}
	if beginsRequestSnapshot(conn, data.SQL) {
		return context.WithValue(ctx, routeViewerBeginKey{}, true)
	}
	return ctx
}

func beginsRequestSnapshot(conn *pgx.Conn, sql string) bool {
	begin, _, _ := strings.Cut(sql, ";")
	begin = strings.Join(strings.Fields(strings.ToLower(begin)), " ")
	return strings.HasPrefix(begin, "begin ") &&
		(strings.Contains(begin, string(pgx.RepeatableRead)) || strings.Contains(begin, string(pgx.Serializable))) &&
		conn.Config().RuntimeParams["role"] == store.RequestRole
}

func (routeViewerTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	census, counted := ctx.Value(routeViewerCensusKey{}).(*routeViewerCensus)
	if !counted {
		return
	}
	census.mu.Lock()
	defer census.mu.Unlock()
	if began, _ := ctx.Value(routeViewerBeginKey{}).(bool); began && data.Err == nil && conn.PgConn().TxStatus() == 'T' {
		census.open(conn)
	}
	if conn.PgConn().TxStatus() == 'I' {
		delete(census.active, conn)
	}
}

func (routeViewerTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if census, counted := ctx.Value(routeViewerCensusKey{}).(*routeViewerCensus); counted {
		if data.Batch.Len() > 0 && beginsRequestSnapshot(conn, data.Batch.QueuedQueries[0].SQL) {
			census.mu.Lock()
			census.open(conn)
			census.mu.Unlock()
		}
		for _, query := range data.Batch.QueuedQueries {
			if isViewerResolve(query.SQL) {
				census.recorder(conn).TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
			}
		}
	}
	return ctx
}

func (routeViewerTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (routeViewerTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	census, counted := ctx.Value(routeViewerCensusKey{}).(*routeViewerCensus)
	if !counted {
		return
	}
	census.mu.Lock()
	defer census.mu.Unlock()
	if conn.PgConn().TxStatus() == 'I' {
		delete(census.active, conn)
	}
}

func TestEveryRouteResolvesItsViewer(t *testing.T) {
	t.Parallel()
	const caller = "alice"
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: routeViewerTracer{}})
	resolutions := func(handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, int, []int) {
		census := &routeViewerCensus{}
		ctx := context.WithValue(request.Context(), routeViewerCensusKey{}, census)
		answer := serveAnswer(t, handler, request.WithContext(ctx))
		census.mu.Lock()
		open := len(census.active)
		census.mu.Unlock()
		if open != 0 {
			t.Errorf("%s %s left %d counted snapshots open", request.Method, request.URL.Path, open)
		}
		ordinary, snapshots := census.resolutions()
		return answer, ordinary, snapshots
	}

	routes := served.routes()
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		request := newDispatchRequest(t, route.Method, readOnlyProbePath(route.Pattern), nil, caller)
		_, ordinary, snapshots := resolutions(handler, request)
		if ordinary > 1 {
			t.Errorf("%s resolved its caller's ordinary viewer %d times for one request, want once at most", name, ordinary)
		}
		for index, resolved := range snapshots {
			if resolved != 1 {
				t.Errorf("%s resolved its caller's viewer %d times in snapshot %d of %d, want once", name, resolved, index+1, len(snapshots))
			}
		}
	}

	fixture := buildFullIssueRead(t, handler)
	exercisedSnapshots := 0
	for _, target := range []string{
		"/api/v1/issues?project=BATCH",
		"/api/v2/issues?project=BATCH",
		"/api/v2/projects/BATCH/issues",
		"/api/v1/issues/" + fixture.key,
		issueRowReadPath(fixture.key),
		"/api/v2/issues/" + fixture.key + "/map",
		"/api/v2/issues/" + fixture.key + "/tree",
	} {
		request := newDispatchRequest(t, http.MethodGet, target, nil, caller)
		answer, ordinary, snapshots := resolutions(handler, request)
		if answer.Code != http.StatusOK {
			t.Fatalf("count the successful read %s: %d %s", target, answer.Code, answer.Body)
		}
		if ordinary != 1 {
			t.Errorf("%s resolved its ordinary viewer %d times, want once", target, ordinary)
		}
		for index, count := range snapshots {
			if count != 1 {
				t.Errorf("%s snapshot %d of %d resolved %d times, want its shared boundary's once", target, index+1, len(snapshots), count)
			}
		}
		exercisedSnapshots += len(snapshots)
	}
	if exercisedSnapshots == 0 {
		t.Fatal("the successful issue reads opened no counted content snapshot")
	}

	ran := 0
	for index, route := range routes {
		name := route.Method + " " + route.Pattern
		var role, person string
		var failed error
		reached := false
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			reached = true
			for range 2 {
				if failed = served.deps.Store.Pool.QueryRow(r.Context(), `select current_user::text, coalesce(dispatch_viewer_person(), '')`).
					Scan(&role, &person); failed != nil {
					break
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
		chain := http.NewServeMux()
		chain.HandleFunc(name, served.routeHandler(route))
		var body any
		if route.Method != http.MethodGet {
			body = routeProbePayload(route)
		}
		request := newDispatchRequest(t, route.Method, readOnlyProbePath(route.Pattern), body, caller)
		request.Header.Set(contracts.IdempotencyKeyHeader, "route-viewer-"+strconv.Itoa(index))
		_, resolved, snapshots := resolutions(chain, request)
		for _, snapshot := range snapshots {
			resolved += snapshot
		}
		wantPerson, wantResolved := model.CanonicalLogin(caller), 1
		if route.Caller.Kind.facts().noCredential {
			wantPerson, wantResolved = "", 0
		}
		switch {
		case !reached:
			continue
		case failed != nil:
			t.Errorf("%s: a statement of its handler failed: %v", name, failed)
		case role != store.RequestRole || person != wantPerson:
			t.Errorf("%s ran its handler's statements as %q for %q, want %s for %q", name, role, person, store.RequestRole, wantPerson)
		case resolved != wantResolved:
			t.Errorf("%s resolved its caller's viewer %d times for one request, want %d", name, resolved, wantResolved)
		}
		ran++
	}
	if ran < len(routes)/3 {
		t.Errorf("%d of %d rows ran their handler, so the walk proves too few: a layer refuses the probes of the others", ran, len(routes))
	}
}
