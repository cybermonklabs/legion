//go:build testhooks

package main

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func triggersByTable(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct root.relname || '.' || t.tgname
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_class root on root.oid = coalesce(pg_partition_root(c.oid), c.oid)
		where not t.tgisinternal and root.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	held := map[string]bool{}
	for _, name := range names {
		held[name] = true
	}
	return held
}

// TestTheKeyFillKnowsEachTriggerThatOnlyAServerInstalls: no migration makes these triggers, so no other database of a test
// has them, and the fill would meet one that it does not know in production alone. The pass has ended once the count that
// its last sweep deletes is gone.
func TestTheKeyFillKnowsEachTriggerThatOnlyAServerInstalls(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	migrated := triggersByTable(t, database)
	if _, err := database.Pool.Exec(t.Context(), `insert into embeddings_write_counts (class, n, at) values ('insert', 1, now() - interval '36 days')`); err != nil {
		t.Fatalf("store a count that the maintenance pass deletes: %v", err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1s",
	}})
	process.waitHealthy(t)
	testwait.Eventually(t, "a maintenance pass of the server to end with its triggers installed", func() bool {
		var triggers []string
		var left int
		if err := database.Pool.QueryRow(context.Background(), `select
			(select coalesce(array_agg(coalesce(obj_description(oid, 'pg_trigger'), '')), '{}') from pg_trigger
				where tgrelid = 'public.embeddings'::regclass and starts_with(tgname::text, 'embeddings_write_counts_')),
			(select count(*) from embeddings_write_counts where at < now() - interval '35 days')`).Scan(&triggers, &left); err != nil {
			t.Fatalf("read what the maintenance pass did: %v", err)
		}
		if left != 0 || len(triggers) != 3 || triggers[0] != triggers[1] || triggers[0] != triggers[2] {
			return false
		}
		_, err := time.Parse(time.RFC3339Nano, triggers[0])
		return err == nil
	})

	installed := triggersByTable(t, database)
	maps.DeleteFunc(installed, func(name string, _ bool) bool { return migrated[name] })
	var known []string
	for table, triggers := range store.ServerTriggersForTest() {
		for trigger := range triggers {
			known = append(known, table+"."+trigger)
		}
	}
	slices.Sort(known)
	if only := slices.Sorted(maps.Keys(installed)); !slices.Equal(only, known) {
		t.Errorf("only a server installs the triggers %q, and the key fill knows %q (serverTriggers in store/key_fill_guard.go)", only, known)
	}
}
