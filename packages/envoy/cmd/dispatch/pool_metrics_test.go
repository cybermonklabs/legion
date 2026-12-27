package main

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestTheMetricsCarryEveryPoolThatConnectionsPerProcessCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := storetest.Open(t)
	config := fixture.Pool.Config()
	config.MaxConns = store.SharedPurpose.Size
	config.MinConns = 0
	config.MinIdleConns = 0
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("construct the unopened shared pool: %v", err)
	}
	database := &store.Store{Pool: store.NewPool(shared)}
	t.Cleanup(database.Pool.Close)

	declare := func(spec store.Purpose) *store.PurposePool {
		t.Helper()
		pool := store.NewPurposePool(database.Pool, spec)
		t.Cleanup(pool.Close)
		return pool
	}
	health := newHealthProbe(database.Pool)
	t.Cleanup(health.Close)
	lanes := ratelimit.NewGraphQLLanes(database.Pool, store.Budget{})
	t.Cleanup(lanes.Close)
	state := &startupState{
		database:      database,
		health:        health,
		githubLanes:   lanes,
		listen:        declare(listenPurpose),
		leasePool:     declare(leasePurpose),
		outboxPurpose: declare(outbox.PoolPurpose),
		relayPurpose:  declare(outbox.RelayPurpose),
		horizon:       declare(events.HorizonPurpose),
		textTrees:     declare(texttreefill.PoolPurpose),
	}
	documents := docs.New(docs.Deps{
		Store: database, Dedicated: storetest.Dedicated(t, database.Pool),
		Events: events.NewBroker(), Horizon: state.horizon,
	})
	t.Cleanup(documents.ClosePools)
	state.documentService = documents
	rooms, roomAppends := documents.RoomPools()
	purposePools := map[string]*store.PurposePool{
		"rooms":        rooms,
		"room-appends": roomAppends,
		"compaction":   documents.CompactionPool(),
		"listen":       state.listen,
		"leases":       state.leasePool,
		"outbox":       state.outboxPurpose,
		"relay":        state.relayPurpose,
		"horizon":      state.horizon,
		"text-trees":   state.textTrees,
	}
	registry := metrics.New()
	registerPoolMetrics(registry, state.metricPools(nil))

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

	body, cold := scrape()
	for _, metricName := range []string{
		"dispatch_db_pool_in_use_conns",
		"dispatch_db_pool_open_conns",
		"dispatch_db_pool_max_conns",
	} {
		byPool := cold[metricName]
		if _, ok := byPool["requests"]; !ok || len(byPool) != 1 {
			t.Errorf("cold %s pools = %v, want only requests\nscrape:\n%s", metricName, byPool, body)
		}
	}
	for _, metricName := range []string{"dispatch_db_pool_in_use_conns", "dispatch_db_pool_open_conns"} {
		if got := cold[metricName]["requests"]; got != 0 {
			t.Errorf("cold %s{pool=\"requests\"} = %d, want 0", metricName, got)
		}
	}
	if got := cold["dispatch_db_pool_max_conns"]["requests"]; got != int64(store.SharedPurpose.Size) {
		t.Errorf("cold dispatch_db_pool_max_conns{pool=\"requests\"} = %d, want %d", got, store.SharedPurpose.Size)
	}
	if stat := database.Pool.Stat(); stat.TotalConns() != 0 || stat.NewConnsCount() != 0 || stat.AcquireCount() != 0 {
		t.Errorf("cold scrape left shared total=%d, created=%d, acquisitions=%d, want all zero",
			stat.TotalConns(), stat.NewConnsCount(), stat.AcquireCount())
	}
	for name, pool := range purposePools {
		if stat := pool.Stat(); stat != nil {
			t.Errorf("cold scrape opened the %s purpose pool", name)
		}
	}
	if stat := health.Stat(); stat != nil {
		t.Error("cold scrape opened the health purpose pool")
	}
	if bulk, targeted := lanes.Stats(); bulk != nil || targeted != nil {
		t.Error("cold scrape opened a GitHub GraphQL lane purpose pool")
	}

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
	registry = metrics.New()
	registerPoolMetrics(registry, state.metricPools(registration))
	for name, pool := range purposePools {
		if _, err := pool.Open(); err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
	}
	if err := health.PingWithin(ctx, time.Minute); err != nil {
		t.Fatalf("open the health pool: %v", err)
	}
	for _, bulk := range []bool{false, true} {
		release, err := lanes.TakeGraphQLSlot(ctx, 1, bulk)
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

	wantMax := map[string]int64{
		"requests":                int64(store.SharedPurpose.Size),
		"rooms":                   int64(docs.RoomsPurpose.Size),
		"room-appends":            int64(docs.RoomAppendsPurpose.Size),
		"compaction":              int64(docs.CompactionPurpose.Size),
		"health":                  int64(healthPurpose.Size),
		"listen":                  int64(listenPurpose.Size),
		"leases":                  int64(leasePurpose.Size),
		"outbox":                  int64(outbox.PoolPurpose.Size),
		"relay":                   int64(outbox.RelayPurpose.Size),
		"horizon":                 int64(events.HorizonPurpose.Size),
		"text-trees":              int64(texttreefill.PoolPurpose.Size),
		"github-graphql-bulk":     int64(ratelimit.BulkGraphQLPurpose.Size),
		"github-graphql-targeted": int64(ratelimit.TargetedGraphQLPurpose.Size),
		"registry":                processes.RegistryPoolSize,
	}
	if sizes := got["dispatch_db_pool_max_conns"]; !maps.Equal(sizes, wantMax) {
		t.Errorf("dispatch_db_pool_max_conns = %v, want each pool's own size %v", sizes, wantMax)
	}

	var maxSum int64
	for pool, maxConns := range got["dispatch_db_pool_max_conns"] {
		if pool == "listen" {
			continue
		}
		maxSum += maxConns
	}
	if total := maxSum + int64(listenerConnections+hnswfreeze.Connections+store.HealthRetirementAllowance); total != int64(connectionsPerProcess()) {
		t.Errorf("sum(dispatch_db_pool_max_conns without listen) (%d) + listenerConnections (%d) + hnswfreeze.Connections (%d) + store.HealthRetirementAllowance (%d) = %d, want connectionsPerProcess() (%d)",
			maxSum, listenerConnections, hnswfreeze.Connections, store.HealthRetirementAllowance, total, connectionsPerProcess())
	}

	release()
	_, after := scrape()
	if after["dispatch_db_pool_in_use_conns"]["requests"] != 0 {
		t.Errorf(`after release, dispatch_db_pool_in_use_conns{pool="requests"} = %d, want 0`, after["dispatch_db_pool_in_use_conns"]["requests"])
	}
}
