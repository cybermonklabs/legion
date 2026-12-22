package testpg

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Every clone runs with plan_cache_mode = force_generic_plan (testdb.GenericPlans), and the
// setting is the database's own (pg_settings.source 'database'), read through a pool, since Clone's
// URL carries the pool keys only a pgx pool reads.
func TestEveryCloneRunsGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, Clone(t, "legion_testpg_plans"))
	if err != nil {
		t.Fatalf("open a pool on the clone: %v", err)
	}
	defer pool.Close()
	var setting, source string
	if err := pool.QueryRow(ctx, `select setting, source from pg_settings where name = 'plan_cache_mode'`).Scan(&setting, &source); err != nil {
		t.Fatalf("read plan_cache_mode on the clone: %v", err)
	}
	if setting != "force_generic_plan" || source != "database" {
		t.Errorf("the clone runs with plan_cache_mode = %s, from the %s; want force_generic_plan, set on the database", setting, source)
	}
}
