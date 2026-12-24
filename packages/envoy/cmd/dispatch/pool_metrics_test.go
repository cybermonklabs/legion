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

// TestTheMetricsCarryEveryPoolThatConnectionsPerProcessCounts is the pool-metrics inventory: with
// every pool of a serving process opened - the shared pool, each purpose pool the boot declares on
// startupState (metricPools reads them there), the document service's three, the two GitHub
// GraphQL lanes and the health probe's - and a process registered, scraping /metrics carries the
// three connection gauges for exactly the fourteen pools, reports a held connection of the shared
// pool in dispatch_db_pool_in_use_conns{pool="requests"}, and sums every pool's max_conns but
// listen's, plus listenerConnections, hnswfreeze.Connections and store.HealthRetirementAllowance,
// to connectionsPerProcess. listen is left out of that sum because its one-connection pool bounds
// dials in flight; the connections it hands off are hijacked out of it and counted by
// listenerConnections. The HNSW freeze's one direct connection and a retiring health backend
// belong to no pool, so no gauge carries them. A pool connectionsPerProcess counts (budgetedPools)
// that the metrics leave out fails the sum.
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

	open := func(name string, pool *store.PurposePool) *store.PurposePool {
		t.Helper()
		if _, err := pool.Open(); err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		return pool
	}
	declare := func(spec store.Purpose) *store.PurposePool {
		t.Helper()
		pool := store.NewPurposePool(database.Pool, spec)
		t.Cleanup(pool.Close)
		return open(spec.Name, pool)
	}
	documents := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker()})
	t.Cleanup(documents.ClosePools)
	rooms, roomAppends := documents.RoomPools()
	open("rooms", rooms)
	open("room-appends", roomAppends)
	open("compaction", documents.CompactionPool())
	health := newHealthProbe(database.Pool)
	t.Cleanup(health.Close)
	if err := health.PingWithin(ctx, time.Minute); err != nil {
		t.Fatalf("open the health pool: %v", err)
	}
	lanes := ratelimit.NewGraphQLLanes(database.Pool, store.Budget{})
	t.Cleanup(lanes.Close)
	for _, bulk := range []bool{false, true} {
		release, err := lanes.TakeGraphQLSlot(ctx, 1, bulk)
		if err != nil {
			t.Fatalf("open the GitHub GraphQL lane pool (bulk %t): %v", bulk, err)
		}
		release()
	}
	state := &startupState{
		database:        database,
		documentService: documents,
		health:          health,
		githubLanes:     lanes,
		listen:          declare(listenPurpose),
		leasePool:       declare(leasePurpose),
		outboxPurpose:   declare(outbox.PoolPurpose),
		relayPurpose:    declare(outbox.RelayPurpose),
		horizon:         declare(events.HorizonPurpose),
		textTrees:       declare(texttreefill.PoolPurpose),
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
	registerPoolMetrics(registry, state.metricPools(registration))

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
