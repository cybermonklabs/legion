//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConfiguredStoreUsesAPIRoomsPoolLimits(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	for _, shared := range []int{5, 16} {
		t.Run(strconv.Itoa(shared), func(t *testing.T) {
			boot := bootConfig{
				DatabaseURL: dsn, Roles: rolestest.Of(roles.API, roles.Rooms),
				PoolSizes: store.PoolSizes{
					Shared: new(shared), Rooms: new(2), RoomAppends: new(3), Compaction: new(3), EventHorizon: new(3),
				},
			}
			for _, serving := range []bool{false, true} {
				t.Run(fmt.Sprintf("serving=%t", serving), func(t *testing.T) {
					ctx := testwait.Context(t)
					var database *store.Store
					var err error
					want := shared
					if serving {
						database, err = openServerStore(ctx, boot, store.NewLeaseCallers(boot.Roles), nil)
						_, want = store.SharedPartsFor(boot.Roles, boot.PoolSizes)
					} else {
						database, err = openConfiguredStore(ctx, boot)
					}
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(database.Pool.Close)
					requireConfiguredPoolCapacity(t, database.Pool, int32(want))
					for _, row := range []struct {
						name string
						open func() (configuredPool, error)
						want int32
					}{
						{"rooms", func() (configuredPool, error) { return database.Pool.Rooms() }, 2},
						{"room appends", func() (configuredPool, error) { return database.Pool.RoomAppends() }, 3},
						{"event horizon", func() (configuredPool, error) { return database.Pool.Horizon() }, 3},
						{"compaction", func() (configuredPool, error) { return database.Pool.Compaction() }, 3},
					} {
						t.Run(row.name, func(t *testing.T) {
							pool, err := row.open()
							if err != nil {
								t.Fatal(err)
							}
							requireConfiguredPoolCapacity(t, pool, row.want)
						})
					}
					for name, open := range map[string]func() (*store.Pool, error){
						"outbox": database.Pool.Outbox, "display tree fill": database.Pool.TextTrees,
					} {
						if _, err := open(); !errors.Is(err, store.ErrPoolOutsideRoles) {
							t.Errorf("%s: %v, want ErrPoolOutsideRoles", name, err)
						}
					}
				})
			}
		})
	}
}

type configuredPool interface {
	Acquire(context.Context) (*pgxpool.Conn, error)
	Config() *pgxpool.Config
	Stat() *pgxpool.Stat
}

func requireConfiguredPoolCapacity(t *testing.T, pool configuredPool, want int32) {
	t.Helper()
	if cfg, stat := pool.Config(), pool.Stat(); cfg.MaxConns != want || stat.MaxConns() != want {
		t.Fatalf("MaxConns: config=%d actual=%d, want %d", cfg.MaxConns, stat.MaxConns(), want)
	}
	ctx := testwait.Context(t)
	held := make([]*pgxpool.Conn, 0, want)
	defer func() {
		for _, conn := range held {
			conn.Release()
		}
	}()
	for range want {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire connection %d of %d: %v", len(held)+1, want, err)
		}
		held = append(held, conn)
		var value int
		if err := conn.QueryRow(ctx, "select 1").Scan(&value); err != nil || value != 1 {
			t.Fatalf("query through connection %d: %d, %v", len(held), value, err)
		}
	}
	if got := pool.Stat().AcquiredConns(); got != want {
		t.Fatalf("acquired %d connections, want %d", got, want)
	}
	waiting, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	acquirer, acquired := make(chan uint64, 1), make(chan error, 1)
	go func() {
		acquirer <- goroutinetest.ID()
		extra, err := pool.Acquire(waiting)
		if extra != nil {
			extra.Release()
		}
		acquired <- err
	}()
	id := <-acquirer
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("an acquire beyond the pool's %d connections to wait for one", want), "that acquire", acquired, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.HasPrefix(trace, fmt.Sprintf("goroutine %d [select", id)) && strings.Contains(trace, "semaphore.(*Weighted).Acquire(")
	})
	stopWaiting()
	if err := <-acquired; !errors.Is(err, context.Canceled) {
		t.Fatalf("an acquire beyond %d connections whose caller gave up: %v, want Canceled", want, err)
	}
	held[len(held)-1].Release()
	held = held[:len(held)-1]
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire after releasing one connection: %v", err)
	}
	conn.Release()
}

func TestConfiguredStoreAppliesConditionalBudgetAndIdleSettings(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	dsn = releaseDSN(t, dsn, "pool_max_conn_idle_time", "7m")
	dsn = releaseDSN(t, dsn, "pool_health_check_period", "13s")
	dsn = releaseDSN(t, dsn, "pool_min_conns", "0")
	dsn = releaseDSN(t, dsn, "pool_min_idle_conns", "0")
	for _, row := range []struct {
		name           string
		budget         int
		shared         int
		idle           time.Duration
		wantShared     int32
		wantRooms      int32
		wantIdle       time.Duration
		wantPeriod     time.Duration
		wantRetirement bool
	}{
		{"unset", 0, 16, 0, 16, 3, 7 * time.Minute, 13 * time.Second, false},
		{"budget", store.MinBudget(), 16, 0, 5, 1, 7 * time.Minute, 13 * time.Second, false},
		{"idle", 0, 16, 15 * time.Second, 16, 3, 15 * time.Second, 3 * time.Second, false},
		{"short idle", 0, 16, 100 * time.Millisecond, 16, 3, 100 * time.Millisecond, time.Second, true},
		{"budget and idle", store.MinBudget(), 16, 100 * time.Millisecond, 5, 1, 100 * time.Millisecond, time.Second, true},
		{"budget keeps smaller explicit size", store.ConnectionsPerTestProcess, 5, 0, 5, 3, 7 * time.Minute, 13 * time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot := bootConfig{
				DatabaseURL: dsn, Roles: rolestest.Of(roles.API, roles.Rooms),
				PoolSizes:  store.PoolSizes{Shared: new(row.shared), Rooms: new(3)},
				PoolBudget: row.budget, PoolIdle: row.idle,
			}
			database, err := openConfiguredStore(testwait.Context(t), boot)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(database.Pool.Close)
			rooms, err := database.Pool.Rooms()
			if err != nil {
				t.Fatal(err)
			}
			requireConfiguredPoolCapacity(t, database.Pool, row.wantShared)
			requireConfiguredPoolCapacity(t, rooms, row.wantRooms)
			for name, cfg := range map[string]*pgxpool.Config{"shared": database.Pool.Config(), "rooms": rooms.Config()} {
				if cfg.MaxConnIdleTime != row.wantIdle || cfg.HealthCheckPeriod != row.wantPeriod {
					t.Errorf("%s: idle=%s period=%s, want %s and %s", name, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, row.wantIdle, row.wantPeriod)
				}
			}
			if !row.wantRetirement {
				return
			}
			testwait.Until(t, "shared and rooms pools to retire idle connections", func() ([4]int64, bool) {
				s, r := database.Pool.Stat(), rooms.Stat()
				got := [4]int64{int64(s.TotalConns()), int64(r.TotalConns()), s.MaxIdleDestroyCount(), r.MaxIdleDestroyCount()}
				return got, got[0] == 0 && got[1] == 0 && got[2] > 0 && got[3] > 0
			})
			beforeShared, beforeRooms := database.Pool.Stat().NewConnsCount(), rooms.Stat().NewConnsCount()
			for name, query := range map[string]func() error{
				"shared": func() error { return database.Pool.QueryRow(testwait.Context(t), "select 1").Scan(new(int)) },
				"rooms":  func() error { return rooms.QueryRow(testwait.Context(t), "select 1").Scan(new(int)) },
			} {
				if err := query(); err != nil {
					t.Fatalf("query %s after idle retirement: %v", name, err)
				}
			}
			if database.Pool.Stat().NewConnsCount() <= beforeShared || rooms.Stat().NewConnsCount() <= beforeRooms {
				t.Fatal("a query after idle retirement opened no fresh connection")
			}
		})
	}
}

func TestConfiguredStorePreservesUnsetRolesAndServingLeaseCallers(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DATABASE_URL": storetest.Empty(t)}))
	if err != nil {
		t.Fatal(err)
	}
	for _, serving := range []bool{false, true} {
		t.Run(fmt.Sprintf("serving=%t", serving), func(t *testing.T) {
			ctx := testwait.Context(t)
			var database *store.Store
			var err error
			callers := store.NewLeaseCallers(boot.Roles)
			if serving {
				database, err = openServerStore(ctx, boot, callers, nil)
			} else {
				database, err = openConfiguredStore(ctx, boot)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(database.Pool.Close)
			want := *store.DefaultPoolSizes(roles.All).Shared - store.IndexBuildConnections
			if serving {
				_, want = store.SharedPartsFor(roles.All, store.PoolSizes{})
			}
			if got := database.Pool.Config().MaxConns; got != int32(want) {
				t.Errorf("unset roles shared ceiling = %d, want %d", got, want)
			}
			outbox, err := database.Pool.Outbox()
			if err != nil {
				t.Fatal(err)
			}
			if err := outbox.QueryRow(ctx, "select 1").Scan(new(int)); err != nil {
				t.Fatal(err)
			}
			attached, err := database.Pool.Leases()
			if err != nil {
				t.Fatal(err)
			}
			if serving && attached != callers {
				t.Fatal("serving did not attach its predeclared lease callers")
			}
			if !serving {
				reservation, err := attached.For("migration store test")
				if err != nil {
					t.Fatal(err)
				}
				conn, err := reservation.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				conn.Release()
			}
		})
	}
}

func TestConfiguredStoreRefusesASharedPoolBelowItsFloor(t *testing.T) {
	t.Parallel()
	boot := bootConfig{
		DatabaseURL: storetest.Empty(t), Roles: rolestest.Of(roles.API, roles.Rooms),
		PoolSizes: store.PoolSizes{Shared: new(1)},
	}
	database, err := openConfiguredStore(testwait.Context(t), boot)
	if database != nil {
		database.Pool.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_POOL_SIZE_SHARED") || !strings.Contains(err.Error(), "floor of 5") {
		t.Fatalf("open with shared size 1: %v, want the shared floor refusal", err)
	}
}

func TestMigrateWithConfiguredStorePoolsRunsReleaseAndWait(t *testing.T) {
	t.Parallel()
	for _, shared := range []int{5, 16} {
		t.Run(strconv.Itoa(shared), func(t *testing.T) {
			dsn := storetest.Empty(t)
			env := migrateEnv(t, dsn)
			env["DISPATCH_ROLES"], env["DISPATCH_POOL_SIZE_SHARED"] = "api,rooms", strconv.Itoa(shared)
			env["DISPATCH_TEST_POOL_IDLE"] = "100ms"
			if shared == 5 {
				env["DISPATCH_TEST_POOL_BUDGET"] = strconv.Itoa(store.MinBudget())
			}
			var calls atomic.Int64
			peer := releaseNetworkRecorder(t, &calls, false)
			env["ENVOY_URL"], env["NATS_URLS"] = peer.URL, "ws://"+strings.TrimPrefix(peer.URL, "http://")
			releaseResult(t, env, 0, "completed release build", "migrate")
			database := openReleaseDB(t, dsn)
			migrateEmbeddedVersions(t, database)
			listRepairProject(t, database, env)
			facts.LoadHandWrittenRows(t, database.Pool)
			migrateSQL(t, database, repairPlant)
			requireOneParentReopened(t, releaseResult(t, env, 0, "", "migrate"))
			requireReleaseIssues(t, database, map[string]string{"REL-1": "in_progress -", "REL-2": "todo REL-1"})
			releaseWaitSnapshot(t, env, 0, "")
			if n := migrateRead[int](t, database, `select count(*) from server_processes`); n != 0 {
				t.Errorf("server_processes holds %d rows, want zero", n)
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("migration connected to the NATS or Envoy recorder %d times, want zero", n)
			}
		})
	}
}

func TestMigrateWaitRetiresConfiguredIdleConnections(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	database := openReleaseDB(t, dsn)
	env := migrateEnv(t, dsn)
	env["DISPATCH_ROLES"], env["DISPATCH_POOL_SIZE_SHARED"] = "api,rooms", "5"
	unlock := holdReleaseAssetLock(t, database)
	migration := startReleaseCommand(t, env, "migrate")
	waitForReleaseLock(t, database, "advisory", "%pg_advisory_xact_lock_shared%", 1, migration)
	env["DATABASE_URL"] = releaseDSN(t, dsn, "application_name", "configured-migrate-wait")
	env["DISPATCH_TEST_POOL_IDLE"] = "100ms"
	env["DISPATCH_TEST_POOL_BUDGET"] = strconv.Itoa(store.MinBudget())
	wait := startReleaseCommand(t, env, "migrate", "wait", "--timeout", testwait.PastTheRun.String())
	active := func() int {
		t.Helper()
		select {
		case <-wait.Exited:
			t.Fatalf("migrate wait exited before publication: %s", wait.Output.String())
		default:
		}
		return migrateRead[int](t, database, `select count(*) from pg_stat_activity
			where datname = current_database() and application_name = 'configured-migrate-wait'`)
	}
	testwait.Until(t, "migrate wait to open its shared connection", func() (int, bool) {
		n := active()
		return n, n == 1
	})
	testwait.Until(t, "migrate wait to retire its idle shared connection", func() (int, bool) {
		n := active()
		return n, n == 0
	})
	unlock()
	releaseProcessExit(t, migration, 0)
	releaseProcessExit(t, wait, 0)
}

func TestMigrateReleaseReportsItsConfiguredSharedCeiling(t *testing.T) {
	t.Parallel()
	dsn := releaseDSN(t, storetest.Empty(t), "pool_max_conns", "999")
	for _, row := range []struct {
		shared int
		budget int
		want   string
	}{
		{5, 0, "selected pool ceiling is 5."},
		{16, 0, "selected pool ceiling is 16."},
		{16, store.MinBudget(), "selected pool ceiling is 5."},
	} {
		t.Run(fmt.Sprintf("shared=%d/budget=%d", row.shared, row.budget), func(t *testing.T) {
			boot := bootConfig{
				DatabaseURL: dsn, Roles: rolestest.Of(roles.API, roles.Rooms),
				PoolSizes: store.PoolSizes{Shared: new(row.shared)}, PoolBudget: row.budget,
			}
			var out strings.Builder
			err := migrateRelease(testwait.Context(t), boot, "", &out)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("migrate release: %v, want %q", err, row.want)
			}
		})
	}
}
