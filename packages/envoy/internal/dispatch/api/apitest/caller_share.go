//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type DatabaseTimeFloor struct{}

func (DatabaseTimeFloor) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (DatabaseTimeFloor) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	accesslog.TimingOf(ctx).AddDatabase(time.Millisecond, 0)
}

func (DatabaseTimeFloor) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (DatabaseTimeFloor) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (DatabaseTimeFloor) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	accesslog.TimingOf(ctx).AddDatabase(time.Millisecond, 0)
}

func FlooredStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, DatabaseTimeFloor{})
	})
}

type ChargeLog struct {
	mu      sync.Mutex
	charges []accesslogtest.Charge
}

func NewObservedShares(registry *metrics.Registry, clk clock.Clock) (*accesslog.Shares, *ChargeLog) {
	shares := accesslog.NewShares(registry, clk)
	return shares, ObserveCharges(shares)
}

func ObserveCharges(shares *accesslog.Shares) *ChargeLog {
	charged := &ChargeLog{}
	shares.OnChargeForTest(func(kind, key string, spent time.Duration) {
		charged.mu.Lock()
		defer charged.mu.Unlock()
		charged.charges = append(charged.charges, accesslogtest.Charge{Kind: kind, Key: key, Spent: spent})
	})
	return charged
}

func (charged *ChargeLog) All() []accesslogtest.Charge {
	charged.mu.Lock()
	defer charged.mu.Unlock()
	return slices.Clone(charged.charges)
}

type ChargeMeasurement struct {
	handler    http.Handler
	logged     *LogBuffer
	charged    *ChargeLog
	kind       string
	wantStatus int
	seen       int
	before     time.Duration
	Spent      map[string]time.Duration
	Total      time.Duration
	linesMS    int64
	Lines      int64
}

func MeasureCharges(handler http.Handler, logged *LogBuffer, charged *ChargeLog, kind string, wantStatus int) *ChargeMeasurement {
	all := charged.All()
	var before time.Duration
	for _, charge := range all {
		if charge.Kind == kind {
			before += charge.Spent
		}
	}
	return &ChargeMeasurement{
		handler: handler, logged: logged, charged: charged, kind: kind, wantStatus: wantStatus,
		seen: len(all), before: before, Spent: map[string]time.Duration{},
	}
}

func (m *ChargeMeasurement) Send(t *testing.T, request *http.Request, key string) time.Duration {
	t.Helper()
	dbMS := serveAndReadDBms(t, m.handler, m.logged, request, m.wantStatus)
	all := m.charged.All()
	made := all[m.seen:]
	m.seen = len(all)
	if len(made) != 1 || made[0].Kind != m.kind || made[0].Key != key || made[0].Spent.Milliseconds() != dbMS {
		t.Fatalf("%s %s sent as %s %s made the charges %+v, want one charge to %s %s of the %d ms its access line writes as db_ms",
			request.Method, request.URL.Path, m.kind, key, made, m.kind, key, dbMS)
	}
	m.Spent[key] += made[0].Spent
	m.Total += made[0].Spent
	m.linesMS += dbMS
	m.Lines++
	return made[0].Spent
}

func (m *ChargeMeasurement) RequireCounterRose(t *testing.T, registry *metrics.Registry, beforeCounter int64) {
	t.Helper()
	afterCounter := CounterMilliseconds(t, registry, m.kind)
	want := (m.before + m.Total).Milliseconds() - m.before.Milliseconds()
	if rise := afterCounter - beforeCounter; rise != want {
		t.Errorf("counter %s{caller_kind=%q} rose by %d ms (from %d to %d), want %d ms: the %v its %d requests were charged (db_ms %d on their lines) on top of the %v charged before",
			accesslog.CallerDatabaseSeconds, m.kind, rise, beforeCounter, afterCounter, want, m.Total, m.Lines, m.linesMS, m.before)
	}
}

var callerCounterPattern = regexp.MustCompile(`^` + regexp.QuoteMeta(accesslog.CallerDatabaseSeconds) + `\{caller_kind="([^"]+)"\} (\d+)\.(\d{3})$`)

func CounterMilliseconds(t *testing.T, registry *metrics.Registry, kind string) int64 {
	t.Helper()
	text := string(registry.Text(accesslog.CallerDatabaseSeconds))
	for _, line := range strings.Split(text, "\n") {
		match := callerCounterPattern.FindStringSubmatch(line)
		if match == nil || match[1] != kind {
			continue
		}
		seconds, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			t.Fatalf("parse seconds in %q: %v", line, err)
		}
		millis, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			t.Fatalf("parse milliseconds in %q: %v", line, err)
		}
		return seconds*1000 + millis
	}
	t.Fatalf("counter %s for caller_kind=%q not found in:\n%s", accesslog.CallerDatabaseSeconds, kind, text)
	return 0
}

func serveAndReadDBms(t *testing.T, handler http.Handler, logged *LogBuffer, request *http.Request, wantStatus int) int64 {
	t.Helper()
	before := len(AccessLines(t, logged))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code == http.StatusTooManyRequests {
		t.Fatalf("%s %s answered 429 Too Many Requests; a caller's share never refuses a request: %s",
			request.Method, request.URL.Path, response.Body.String())
	}
	if response.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", request.Method, request.URL.Path, response.Code, wantStatus, response.Body.String())
	}
	lines := AccessLines(t, logged)
	if len(lines) != before+1 {
		t.Fatalf("%s %s wrote %d access-log lines, want 1", request.Method, request.URL.Path, len(lines)-before)
	}
	return accesslogtest.Timings(t, lines[before])[0]
}
