package engine_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Text order of distinct keys is not necessarily the order of their advisory lock IDs: the two
// indicated tree names hash to the same lock. Test both that collision and a non-colliding control.
func TestHashedKeyCollisionDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, z  string
		distinct int
	}{
		{"colliding", "36752", 1}, {"noncolliding", "36753", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dsn := testpg.Clone(t, "legion_engine_collision")
			stores := make([]*store.Store, 2)
			engines := make([]*engine.Engine, 2)
			for i := range stores {
				st, err := store.Open(ctx, dsn)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(st.Close)
				stores[i] = st
				engines[i] = newEngine(t, engine.Config{Pool: st.PG(), Workers: 2})
			}
			x, y, z := engine.Tree("223148"), engine.Tree("3"), engine.Tree(tc.z)
			if got := count(t, stores[0], `select count(distinct hashtext(k)) from unnest(array['tree/223148', $1]) k`, z.String()); got != tc.distinct {
				t.Fatalf("distinct hashes = %d, want %d", got, tc.distinct)
			}
			holder, err := stores[0].Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/223148'))`); err != nil {
				t.Fatal(err)
			}
			waiting := func() int {
				return count(t, stores[0], `select count(*) from pg_stat_activity where datname = current_database() and wait_event = 'advisory'`)
			}
			errs := make(chan error, 2)
			launch := func(i int, keys []engine.Key) {
				go func() {
					_, err := engines[i].Submit(ctx, engine.Task{Name: fmt.Sprintf("task-%d", i), Keys: keys, Root: engine.NoTree(),
						Open: engine.Write(stores[i].PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) { return engine.Outcome{}, nil })})
					errs <- err
				}()
			}
			launch(0, []engine.Key{x, y})
			testwait.WithinPolling(t, 10*time.Second, 10*time.Millisecond, "first task waits on the held advisory lock", func() bool { return waiting() == 1 })
			launch(1, []engine.Key{y, z})
			time.Sleep(500 * time.Millisecond)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := testwait.Receive(t, "task result", errs); err != nil {
					t.Errorf("overlapping tasks failed: %v", err)
				}
			}
		})
	}
}
