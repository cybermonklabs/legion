//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type RouteViewerCensusKey struct{}
type routeViewerBeginKey struct{}

type RouteViewerCensus struct {
	Mu        sync.Mutex
	ordinary  storetest.StatementRecorder
	snapshots []*storetest.StatementRecorder
	Active    map[*pgx.Conn]*storetest.StatementRecorder
}

func (c *RouteViewerCensus) recorder(conn *pgx.Conn) *storetest.StatementRecorder {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if snapshot := c.Active[conn]; snapshot != nil {
		return snapshot
	}
	return &c.ordinary
}

func (c *RouteViewerCensus) Resolutions() (int, []int) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	snapshots := make([]int, len(c.snapshots))
	for index, snapshot := range c.snapshots {
		snapshots[index] = len(snapshot.Statements())
	}
	return len(c.ordinary.Statements()), snapshots
}

type RouteViewerTracer struct{}

func (RouteViewerTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	census, counted := ctx.Value(RouteViewerCensusKey{}).(*RouteViewerCensus)
	if !counted {
		return ctx
	}
	if IsViewerResolve(data.SQL) {
		census.recorder(conn).TraceQueryStart(ctx, conn, data)
	}
	begin, _, _ := strings.Cut(data.SQL, ";")
	begin = strings.Join(strings.Fields(strings.ToLower(begin)), " ")
	if strings.HasPrefix(begin, "begin ") &&
		(strings.Contains(begin, string(pgx.RepeatableRead)) || strings.Contains(begin, string(pgx.Serializable))) &&
		conn.Config().RuntimeParams["role"] == store.RequestRole {
		return context.WithValue(ctx, routeViewerBeginKey{}, true)
	}
	return ctx
}

func (RouteViewerTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	census, counted := ctx.Value(RouteViewerCensusKey{}).(*RouteViewerCensus)
	if !counted {
		return
	}
	census.Mu.Lock()
	defer census.Mu.Unlock()
	if began, _ := ctx.Value(routeViewerBeginKey{}).(bool); began && data.Err == nil && conn.PgConn().TxStatus() == 'T' {
		snapshot := &storetest.StatementRecorder{}
		if census.Active == nil {
			census.Active = make(map[*pgx.Conn]*storetest.StatementRecorder)
		}
		census.Active[conn] = snapshot
		census.snapshots = append(census.snapshots, snapshot)
	}
	if conn.PgConn().TxStatus() == 'I' {
		delete(census.Active, conn)
	}
}

func (RouteViewerTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if census, counted := ctx.Value(RouteViewerCensusKey{}).(*RouteViewerCensus); counted {
		for _, query := range data.Batch.QueuedQueries {
			if IsViewerResolve(query.SQL) {
				census.recorder(conn).TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL, Args: query.Arguments})
			}
		}
	}
	return ctx
}

func (RouteViewerTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (RouteViewerTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
