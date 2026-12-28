package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func backendConnectionsFromMetrics(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text("dispatch_db_pool_backend_conns")), "\n") {
		if value, ok := strings.CutPrefix(line, "dispatch_db_pool_backend_conns "); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read backend count %q: %v", line, err)
			}
			return count
		}
	}
	t.Fatal("the metrics omit the actual backend count")
	return 0
}

// TestTheMetricsCarryEveryPoolThatConnectionsPerProcessCounts is the pool-metrics inventory: with
// every pool of the store opened, acquired from and a process registered, store.PoolAcquireMetric
// observes a wait of each of the fourteen pools, and scraping /metrics carries the three
// connection gauges for exactly those pools (thirteen of store.Pool.Stats plus registry), reports
// a held connection of the shared pool in dispatch_db_pool_in_use_conns{pool="requests"}, and sums
// every pool's max_conns but listen's, plus store.ListenerConnections,
// store.HNSWFreezeConnections and store.HealthRetirementConnections, to
// store.ConnectionsPerProcess. listen is left out of that sum because its one-connection pool
// bounds dials in flight; the connections it hands off are hijacked out of it and counted by
// store.ListenerConnections. The HNSW freeze's one direct connection and a retiring health
// backend belong to no pool, so no gauge carries them. store.BackendConnectionsMetric counts each
// live backend once, pooled, hijacked or direct, as pg_stat_activity does, and no failed connection.
func TestTheMetricsCarryEveryPoolThatConnectionsPerProcessCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	registry := metrics.New()
	database.Pool.ObserveAcquires(registry)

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
	var initial int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and backend_type='client backend'`).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	if count, measured := database.Pool.BackendConnections(); !measured || count != initial {
		t.Fatalf("the already-open shared and registry backends count as %d (measured=%t), PostgreSQL has %d", count, measured, initial)
	}

	touch := func(pool *pgxpool.Pool, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		connection, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		connection.Release()
	}
	touch(database.Pool.Rooms())
	touch(database.Pool.RoomAppends())
	touch(database.Pool.Compaction())
	touch(database.Pool.Horizon())

	if _, err := database.Pool.Healthy(ctx); err != nil {
		t.Fatalf("open health pool: %v", err)
	}
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open listener pool: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open leases pool: %v", err)
	}
	lease, err := callers.For("pool-metrics")
	if err != nil {
		t.Fatal(err)
	}
	leased, err := lease.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	leased.Release()
	if err := database.Pool.OpenRelay(); err != nil {
		t.Fatalf("open relay pool: %v", err)
	}
	for _, open := range []func() (*store.Pool, error){database.Pool.Outbox, database.Pool.TextTrees} {
		pool, err := open()
		if err != nil {
			t.Fatal(err)
		}
		connection, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		connection.Release()
	}
	relay, err := database.Pool.Acquire(store.OnRelayPool(ctx))
	if err != nil {
		t.Fatal(err)
	}
	relay.Release()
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

	testwait.Until(t, "every relay connection to finish its eager dial", func() (int32, bool) {
		stats := collectPoolStats(database.Pool, registration)
		var constructing int32
		for _, pool := range stats {
			constructing += pool.Stat.ConstructingConns()
		}
		return constructing, constructing == 0
	})

	stats := collectPoolStats(database.Pool, registration)
	waits := string(registry.Text(store.PoolAcquireMetric))
	observed := map[string]bool{}
	for line := range strings.SplitSeq(waits, "\n") {
		if rest, ok := strings.CutPrefix(line, store.PoolAcquireMetric+`_count{pool="`); ok {
			pool, _, _ := strings.Cut(rest, `"`)
			observed[pool] = true
		}
	}
	for _, pool := range stats {
		if pool.Stat.AcquireCount() == 0 {
			t.Errorf("the fixture never acquired from pool %q", pool.Name)
		}
	}
	if len(observed) != len(stats) {
		t.Errorf("the fixture acquired from %d pools, but %s observes waits of %d: %v\n%s", len(stats), store.PoolAcquireMetric, len(observed), observed, waits)
	}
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
		"github-graphql-bulk",
		"github-graphql-targeted",
		"health",
		"horizon",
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
	if total := maxSum + store.ListenerConnections + store.HNSWFreezeConnections + store.HealthRetirementConnections; total != store.ConnectionsPerProcess {
		t.Errorf("sum(dispatch_db_pool_max_conns without listen) (%d) + store.ListenerConnections (%d) + store.HNSWFreezeConnections (%d) + store.HealthRetirementConnections (%d) = %d, want store.ConnectionsPerProcess (%d)",
			maxSum, store.ListenerConnections, store.HNSWFreezeConnections, store.HealthRetirementConnections, total, store.ConnectionsPerProcess)
	}

	beforeDirect := backendConnectionsFromMetrics(t, registry)
	dedicated, err := database.Pool.Dedicated(ctx, "pool-metrics-test-dedicated")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dedicated.Close(context.Background()) })
	direct, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = direct.Close(context.Background()) })
	if count := backendConnectionsFromMetrics(t, registry); count != beforeDirect+2 {
		t.Errorf("two actual direct connections changed backend count from %d to %d, want %d", beforeDirect, count, beforeDirect+2)
	}
	var actual int64
	if err := conn.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and backend_type='client backend'`).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if count := backendConnectionsFromMetrics(t, registry); count != actual {
		t.Errorf("the metric counts %d actual backends, PostgreSQL counts %d", count, actual)
	}
	for _, connection := range []*pgx.Conn{dedicated, direct} {
		if err := connection.Close(ctx); err != nil {
			t.Fatal(err)
		}
		<-connection.PgConn().CleanupDone()
	}
	if count := backendConnectionsFromMetrics(t, registry); count != beforeDirect {
		t.Errorf("closing both direct connections leaves %d backends, want %d", count, beforeDirect)
	}
	actual -= 2

	if err := listener.Close(ctx); err != nil {
		t.Fatal(err)
	}
	<-listener.PgConn().CleanupDone()
	if count := backendConnectionsFromMetrics(t, registry); count != actual-1 {
		t.Errorf("closing the original hijacked listener leaves %d backends, want %d", count, actual-1)
	}
	actual--
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	rejected := database.Pool.Config().ConnConfig
	if failed, err := pgx.ConnectConfig(cancelled, rejected); err == nil {
		_ = failed.Close(ctx)
		t.Fatal("connecting on a canceled context succeeded")
	}
	rejected.Database += "_absent"
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	if failed, err := pgx.ConnectConfig(bounded, rejected); err == nil {
		_ = failed.Close(ctx)
		t.Error("connecting to an absent database succeeded")
	}
	cancel()
	if count := backendConnectionsFromMetrics(t, registry); count != actual {
		t.Errorf("a failed connection changed backend count to %d, want %d", count, actual)
	}

	release()
	_, after := scrape()
	if after["dispatch_db_pool_in_use_conns"]["requests"] != 0 {
		t.Errorf(`after release, dispatch_db_pool_in_use_conns{pool="requests"} = %d, want 0`, after["dispatch_db_pool_in_use_conns"]["requests"])
	}
	if count := backendConnectionsFromMetrics(t, registry); count != actual {
		t.Errorf("releasing a pooled connection changed the actual backend count to %d, want %d", count, actual)
	}
}
