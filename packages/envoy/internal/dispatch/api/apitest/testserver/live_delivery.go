//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type commitObservationKey struct{}

type observedCommitKey struct{}

type commitObservationContext struct {
	context.Context
	recorderKey any
	clock       *clocktest.Fake
	delay       time.Duration
	committed   atomic.Bool
	observed    atomic.Bool
}

func (c *commitObservationContext) Value(key any) any {
	if key == (commitObservationKey{}) {
		return c
	}
	if c.recorderKey == nil {
		c.recorderKey = key
	}
	if key == c.recorderKey && c.committed.Load() && c.observed.CompareAndSwap(false, true) {
		fmt.Printf("DBG advance at %s\n%s\n", time.Now().Format(time.RFC3339Nano), debug.Stack())
		c.clock.Advance(c.delay)
	}
	return c.Context.Value(key)
}

type CommitObservationTrace struct{}

func (CommitObservationTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(strings.TrimSpace(data.SQL), "commit") {
		if observed, _ := ctx.Value(commitObservationKey{}).(*commitObservationContext); observed != nil {
			return context.WithValue(ctx, observedCommitKey{}, observed)
		}
	}
	return ctx
}

func (CommitObservationTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if observed, _ := ctx.Value(observedCommitKey{}).(*commitObservationContext); observed != nil && data.Err == nil {
		fmt.Printf("DBG commit ended at %s\n%s\n", time.Now().Format(time.RFC3339Nano), debug.Stack())
		observed.committed.Store(true)
	}
}

func ObserveCommittedRequest(t *testing.T, served *api.ServerForTest, fake *clocktest.Fake, delay time.Duration, method, pattern string) (http.Handler, *commitObservationContext) {
	t.Helper()
	observed := &commitObservationContext{clock: fake, delay: delay}
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Method != method || route.Pattern != pattern {
			continue
		}
		handle := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			observed.Context = r.Context()
			accesslog.Caller(observed)
			handle(w, r.WithContext(observed))
		}
		mux := http.NewServeMux()
		mux.HandleFunc(method+" "+pattern, api.ServerRouteHandlerForTest(served, route))
		return mux, observed
	}
	t.Fatalf("the route table has no %s %s", method, pattern)
	return nil, nil
}

func RequireCommitBeforeObservation(t *testing.T, database *store.Store, delivery *events.LiveDelivery, observed *commitObservationContext, committed time.Time, eventTypes ...string) {
	t.Helper()
	if !observed.committed.Load() || !observed.observed.Load() {
		t.Fatal("the request did not reach its observer after a successful commit")
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	for _, eventType := range eventTypes {
		var id int64
		if err := database.Pool.QueryRow(t.Context(), `select id from events where type = $1 order by id desc limit 1`, eventType).Scan(&id); err != nil {
			t.Fatalf("read the %s event: %v", eventType, err)
		}
		if got := times[id]; !got.Equal(committed) {
			t.Errorf("the %s event is timed at %v, want its commit at %v before the observer ended at %v", eventType, got, committed, observed.clock.Now())
		}
	}
}
