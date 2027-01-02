//go:build testhooks

package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheMetricsCarryEveryPoolThatConnectionsPerProcessCounts is the pool-metrics inventory: with
// every pool of the store opened and a process registered, scraping /metrics carries the three
// connection gauges for exactly the seventeen pools (sixteen of store.Pool.Stats plus registry),
// reports a held connection of the shared pool in dispatch_db_pool_in_use_conns{pool="requests"},
// and sums every pool's max_conns but listen's, plus store.ListenerConnections,
// store.HNSWFreezeConnections and store.HealthRetirementConnections, to
// store.ConnectionsPerProcess. listen is left out of that sum because its one-connection pool
// bounds dials in flight; the connections it hands off are hijacked out of it and counted by
// store.ListenerConnections. The HNSW freeze's one direct connection and a retiring health
// backend belong to no pool, so no gauge carries them.
func TestTheMetricsCarryEveryPoolThatConnectionsPerProcessCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	keys, err := auth.ParseSigningKeys("pool-metrics-test-signing-key")
	if err != nil {
		t.Fatalf("parse signing keys: %v", err)
	}
	registration, err := processes.Register(ctx, database.Pool, processes.Instance{
		Commit:      "test",
		SigningKeys: keys.Fingerprints(),
	}, nil)
	if err != nil {
		t.Fatalf("register server process: %v", err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })

	if _, err := database.Pool.Rooms(); err != nil {
		t.Fatalf("open rooms pool: %v", err)
	}
	if _, err := database.Pool.DocumentChecks(); err != nil {
		t.Fatalf("open document-checks pool: %v", err)
	}
	if _, err := database.Pool.RoomAppends(); err != nil {
		t.Fatalf("open room-appends pool: %v", err)
	}
	if _, err := database.Pool.HealthyOn(ctx, nil); err != nil {
		t.Fatalf("open health pool: %v", err)
	}
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open listener pool: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	leases, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("get lease callers: %v", err)
	}
	lease, err := leases.For("pool metrics test")
	if err != nil {
		t.Fatalf("reserve a lease connection: %v", err)
	}
	if _, err := lease.Pool(); err != nil {
		t.Fatalf("open leases pool: %v", err)
	}
	if err := database.Pool.OpenRelay(); err != nil {
		t.Fatalf("open relay pool: %v", err)
	}
	if _, err := database.Pool.Outbox(); err != nil {
		t.Fatalf("open outbox pool: %v", err)
	}
	if _, err := database.Pool.Compaction(); err != nil {
		t.Fatalf("open compaction pool: %v", err)
	}
	if _, err := database.Pool.Horizon(); err != nil {
		t.Fatalf("open horizon pool: %v", err)
	}
	if _, err := database.Pool.EventWakes(); err != nil {
		t.Fatalf("open event wakes pool: %v", err)
	}
	if _, err := database.Pool.TextTrees(); err != nil {
		t.Fatalf("open text-trees pool: %v", err)
	}
	if _, err := database.Pool.IndexBuilds(); err != nil {
		t.Fatalf("open index-builds pool: %v", err)
	}
	for _, bulk := range []bool{false, true} {
		release, err := database.Pool.TakeGraphQLSlot(ctx, 1, bulk)
		if err != nil {
			t.Fatalf("open the GitHub GraphQL lane pool (bulk %t): %v", bulk, err)
		}
		release()
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a shared connection: %v", err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			conn.Release()
		}
	}
	defer release()

	registry := metrics.New()
	registerPoolMetrics(registry, database.Pool, registration)

	scrape := func() (string, map[string]map[string]int64) {
		t.Helper()
		rec := httptest.NewRecorder()
		registry.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /metrics status = %d, want %d", rec.Code, http.StatusOK)
		}
		body := rec.Body.String()
		series := map[string]map[string]int64{}
		re := regexp.MustCompile(`^(dispatch_db_pool_[a-z_]+)\{pool="([^"]+)"\} (-?\d+)$`)
		for _, line := range strings.Split(body, "\n") {
			match := re.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			val, err := strconv.ParseInt(match[3], 10, 64)
			if err != nil {
				t.Fatalf("parse value on %q: %v", line, err)
			}
			if series[match[1]] == nil {
				series[match[1]] = map[string]int64{}
			}
			series[match[1]][match[2]] = val
		}
		return body, series
	}

	body, got := scrape()

	wantPools := []string{
		"compaction",
		"document-checks",
		"event-wakes",
		"github-graphql-bulk",
		"github-graphql-targeted",
		"health",
		"horizon",
		"index-builds",
		"leases",
		"listen",
		"outbox",
		"registry",
		"relay",
		"requests",
		"room-appends",
		"rooms",
		"text-trees",
	}
	for _, metricName := range []string{
		"dispatch_db_pool_in_use_conns",
		"dispatch_db_pool_open_conns",
		"dispatch_db_pool_max_conns",
	} {
		byPool := got[metricName]
		pools := make([]string, 0, len(byPool))
		for p := range byPool {
			pools = append(pools, p)
		}
		slices.Sort(pools)
		if !slices.Equal(pools, wantPools) {
			t.Errorf("%s pools = %v, want %v\nscrape:\n%s", metricName, pools, wantPools, body)
		}
	}

	if !strings.Contains(body, `dispatch_db_pool_in_use_conns{pool="requests"} 1`+"\n") {
		t.Errorf("scrape does not contain dispatch_db_pool_in_use_conns{pool=\"requests\"} 1:\n%s", body)
	}
	if got["dispatch_db_pool_open_conns"]["requests"] < 1 {
		t.Errorf(`dispatch_db_pool_open_conns{pool="requests"} = %d, want >= 1`, got["dispatch_db_pool_open_conns"]["requests"])
	}

	var maxSum int64
	for pool, maxConns := range got["dispatch_db_pool_max_conns"] {
		if pool == "listen" {
			continue
		}
		maxSum += maxConns
	}
	if total := maxSum + int64(store.ListenerConnections) + int64(store.HNSWFreezeConnections) + int64(store.HealthRetirementConnections); total != int64(store.ConnectionsPerProcess) {
		t.Errorf("sum(dispatch_db_pool_max_conns without listen) (%d) + store.ListenerConnections (%d) + store.HNSWFreezeConnections (%d) + store.HealthRetirementConnections (%d) = %d, want store.ConnectionsPerProcess (%d)",
			maxSum, store.ListenerConnections, store.HNSWFreezeConnections, store.HealthRetirementConnections, total, store.ConnectionsPerProcess)
	}

	release()
	_, after := scrape()
	if after["dispatch_db_pool_in_use_conns"]["requests"] != 0 {
		t.Errorf(`after release, dispatch_db_pool_in_use_conns{pool="requests"} = %d, want 0`, after["dispatch_db_pool_in_use_conns"]["requests"])
	}
}

// TestTheMetricsCountDroppedStatementsAndForeignCancelsByPool: a client's end and another session's
// cancel each raise their own series of the pool whose statement they ended, and no other. The
// pools whose connections close as their context ends have no series.
func TestTheMetricsCountDroppedStatementsAndForeignCancelsByPool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	watcher := storetest.Open(t)
	url := watcher.Pool.Config().ConnString()
	server, err := openServerStore(ctx, bootConfig{DatabaseURL: url, Roles: roles.All, PoolBudget: serverPoolBudget(t, url)},
		store.NewLeaseCallers(roles.All), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Pool.Close)
	if _, err := server.Pool.HealthyOn(ctx, nil); err != nil {
		t.Fatalf("open the health pool: %v", err)
	}
	rooms, err := server.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	registry := metrics.New()
	registerPoolMetrics(registry, server.Pool, nil)
	sleeping := func(marker string, query func(ctx context.Context, sql string, args ...any) pgx.Row) (*aborttest.Request, uint32) {
		t.Helper()
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return query(ctx, "select pg_sleep(30) /* "+marker+" */").Scan(nil)
		})
		pid := testwait.Until(t, "the sleep "+marker+" to run", func() (uint32, bool) {
			var pid uint32
			err := watcher.Pool.QueryRow(ctx, `select coalesce(max(pid), 0) from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep' and query like '%pg_sleep(30) /* ' || $1 || ' */'`, marker).Scan(&pid)
			return pid, err == nil && pid != 0
		})
		return request, pid
	}

	left, _ := sleeping("client leaves", server.Pool.QueryRow)
	left.End()
	if err := left.Answer(t, "the sleep whose client left"); err == nil {
		t.Fatal("the sleep whose client left answered no error")
	}
	cancelled, pid := sleeping("cancelled elsewhere", rooms.QueryRow)
	if _, err := watcher.Pool.Exec(ctx, `select pg_cancel_backend($1)`, pid); err != nil {
		t.Fatalf("cancel backend %d from another session: %v", pid, err)
	}
	if err := cancelled.Answer(t, "the sleep another session cancelled"); err == nil {
		t.Fatal("the sleep another session cancelled answered no error")
	}

	rec := httptest.NewRecorder()
	registry.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var got []string
	for line := range strings.Lines(rec.Body.String()) {
		if strings.HasPrefix(line, "dispatch_db_dropped_statements_total") || strings.HasPrefix(line, "dispatch_db_foreign_cancels_total") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	want := []string{
		`dispatch_db_dropped_statements_total{pool="requests",outcome="cancel_refused"} 0`,
		`dispatch_db_dropped_statements_total{pool="requests",outcome="cancel_undelivered"} 0`,
		`dispatch_db_dropped_statements_total{pool="requests",outcome="connection_lost"} 0`,
		`dispatch_db_dropped_statements_total{pool="requests",outcome="kept"} 1`,
		`dispatch_db_dropped_statements_total{pool="requests",outcome="past_bound"} 0`,
		`dispatch_db_dropped_statements_total{pool="rooms",outcome="cancel_refused"} 0`,
		`dispatch_db_dropped_statements_total{pool="rooms",outcome="cancel_undelivered"} 0`,
		`dispatch_db_dropped_statements_total{pool="rooms",outcome="connection_lost"} 0`,
		`dispatch_db_dropped_statements_total{pool="rooms",outcome="kept"} 0`,
		`dispatch_db_dropped_statements_total{pool="rooms",outcome="past_bound"} 0`,
		`dispatch_db_foreign_cancels_total{pool="requests"} 0`,
		`dispatch_db_foreign_cancels_total{pool="rooms"} 1`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("/metrics holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestOnlyTheTestsOwnSessionsSitIdleWithoutALimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	own := storetest.Open(t)
	url := own.Pool.Config().ConnString()
	server, err := openServerStore(ctx, bootConfig{DatabaseURL: url, Roles: roles.All, PoolBudget: serverPoolBudget(t, url)},
		store.NewLeaseCallers(roles.All), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Pool.Close)
	for _, session := range []struct {
		name, want string
		store      *store.Store
	}{{"the test's own", "0", own}, {"a server's, from the same connection string", "15s", server}} {
		var limit string
		if err := session.store.Pool.QueryRow(ctx, `show idle_in_transaction_session_timeout`).Scan(&limit); err != nil {
			t.Fatal(err)
		}
		if limit != session.want {
			t.Errorf("%s session can sit idle in a transaction for %s, want %s", session.name, limit, session.want)
		}
	}
}

func TestTheServerCountsAndLogsASessionEndedForSittingIdle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	watcher := storetest.Open(t)
	registry, logs := metrics.New(), &storetest.LockedLog{}
	database, err := openServerStore(ctx, bootConfig{DatabaseURL: watcher.Pool.Config().ConnString(), Roles: roles.All, PoolBudget: serverPoolBudget(t, watcher.Pool.Config().ConnString())},
		store.NewLeaseCallers(roles.All),
		registerIdleSessionMetric(registry, slog.New(slog.NewTextHandler(logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	requireCount := func(want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		registry.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if line := "dispatch_db_idle_transaction_sessions_ended_total " + want + "\n"; !strings.Contains(rec.Body.String(), line) {
			t.Fatalf("/metrics holds no line %q:\n%s", line, rec.Body.String())
		}
	}
	requireCount("0")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	pid := store.ConnForTest(tx).PgConn().PID()
	if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = 100`); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the idle session to be ended", func() bool {
		backend := storetest.ReadBackend(watcher, pid)
		return backend.Err == nil && !backend.There
	})
	if _, err := tx.Exec(ctx, `select 1`); !store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		t.Fatalf("the idle session's next statement = %v, want %s", err, pgerrcode.IdleInTransactionSessionTimeout)
	}
	requireCount("1")
	line := logs.String()
	for _, part := range []string{"sat idle in a transaction", "pool=shared ", "backend_pid=" + strconv.FormatUint(uint64(pid), 10) + " ", "TestTheServerCountsAndLogsASessionEndedForSittingIdle (pool_metrics_test.go:"} {
		if !strings.Contains(line, part) {
			t.Errorf("the log of the ended session is %q, want it to hold %q", line, part)
		}
	}
}

// TestTheMetricsCarryTheRequestPlacesOfEachPool holds a connection for a request and one for the server itself on a pool that
// lets a new request in up to half of its connections.
func TestTheMetricsCarryTheRequestPlacesOfEachPool(t *testing.T) {
	t.Parallel()
	database := storetest.WithConnectionWaits(t, storetest.Open(t), connwait.DefaultBounds, store.WithRequestShare(0.5))
	registry := metrics.New()
	registerPoolMetrics(registry, database.Pool, nil)
	scraped := func() string {
		answer := httptest.NewRecorder()
		registry.Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return answer.Body.String()
	}
	require := func(when string, taken int) {
		t.Helper()
		body := scraped()
		for name, want := range map[string]int{"taken": taken, "waiting": 0, "limit": int(database.Pool.Config().MaxConns) / 2} {
			if line := "dispatch_db_request_places_" + name + `{pool="requests"} ` + strconv.Itoa(want) + "\n"; !strings.Contains(body, line) {
				t.Errorf("%s, GET /metrics has no line %q:\n%s", when, line, body)
			}
		}
	}
	own, err := database.Pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatalf("take a connection for the server: %v", err)
	}
	defer own.Release()
	if body := scraped(); strings.Contains(body, `dispatch_db_request_places_taken{pool=`) {
		t.Errorf("before any request, GET /metrics has places:\n%s", body)
	}
	accesslog.HandlerOn("/test/places", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		connection, err := database.Pool.Acquire(r.Context())
		if err != nil {
			t.Errorf("take a connection for the request: %v", err)
			return
		}
		require("while a request holds a connection", 1)
		connection.Release()
	}), nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, "/test/places", nil))
	require("once the request gave it back", 0)
}
