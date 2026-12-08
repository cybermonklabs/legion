package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bounded, cancel := BoundAfterAcquire(ctx, time.Minute, time.Second)
	defer cancel()
	check := func(t *testing.T, config *pgxpool.Config, copied bool) {
		t.Helper()
		if config.ShouldPing == nil {
			t.Fatal("the daemon store's explicit ShouldPing is nil")
		}
		for _, acquire := range []struct {
			name     string
			ctx      context.Context
			idle     time.Duration
			ordinary bool
		}{
			{"fresh", ctx, 0, false},
			{"at the idle threshold", ctx, time.Second, false},
			{"past the idle threshold", ctx, time.Second + time.Nanosecond, true},
			{"bounded fresh", bounded, 0, false},
			{"bounded at the idle threshold", bounded, time.Second, false},
			{"bounded past the idle threshold", bounded, time.Second + time.Nanosecond, false},
		} {
			want := copied || acquire.ordinary
			if got := config.ShouldPing(acquire.ctx, pgxpool.ShouldPingParams{IdleDuration: acquire.idle}); got != want {
				t.Errorf("%s ShouldPing = %t, want %t", acquire.name, got, want)
			}
		}
	}
	rows := []struct {
		name      string
		configure func(*pgxpool.Config)
		ordinary  bool
	}{
		{name: "copy policy", configure: testdb.PingEveryAcquireForTest},
		{name: "nil policy"},
		{name: "ordinary opener", ordinary: true},
	}
	t.Run("PoolConfigConfiguredForTest", func(t *testing.T) {
		const dsn = "postgres://copy_policy@127.0.0.1:1/postgres?sslmode=disable"
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				var config *pgxpool.Config
				var err error
				if row.ordinary {
					config, err = PoolConfig(dsn)
				} else {
					config, err = PoolConfigConfiguredForTest(dsn, row.configure)
				}
				if err != nil {
					t.Fatal(err)
				}
				pool, err := pgxpool.NewWithConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				check(t, pool.Config(), row.configure != nil)
			})
		}
	})
	t.Run("OpenConfiguredForTest", func(t *testing.T) {
		dsn := testdb.Database(t, "legion_store_copy_policy")
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				var database *Store
				var err error
				if row.ordinary {
					database, err = Open(ctx, dsn)
				} else {
					database, err = OpenConfiguredForTest(ctx, dsn, row.configure)
				}
				if err != nil {
					t.Fatal(err)
				}
				defer database.Pool().Close()
				check(t, database.Pool().Config(), row.configure != nil)
				if err := database.Pool().Ping(bounded); err != nil {
					t.Fatalf("bounded acquire: %v", err)
				}
			})
		}
	})
}
