package engine_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Two independent engines take their database locks in the same key order. Every task finishes,
// and each engine's commits for each key follow that engine's submission order.
func TestMultiKeyTasksKeepOneOrderAndNeverDeadlock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dsn := testpg.Clone(t, "legion_engine_multikey")
	stores := make([]*store.Store, 2)
	engines := make([]*engine.Engine, 2)
	for i := range stores {
		st, err := store.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		stores[i] = st
		engines[i] = newEngine(t, engine.Config{Pool: st.PG(), Workers: 4})
	}
	if _, err := stores[0].Pool().Exec(ctx, `create table engine_order (id bigint generated always as identity primary key, k text not null, engine_id int not null, seq int not null)`); err != nil {
		t.Fatal(err)
	}
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 0))
	keys := []engine.Key{engine.Tree("a"), engine.Tree("b"), engine.Tree("c"), engine.Tree("d")}
	const tasks = 200
	plans := make([][][]engine.Key, len(engines))
	want := make(map[string]int)
	for ei := range engines {
		plans[ei] = make([][]engine.Key, tasks)
		for seq := range tasks {
			for _, idx := range rng.Perm(len(keys))[:1+rng.IntN(3)] {
				key := keys[idx]
				plans[ei][seq] = append(plans[ei][seq], key)
				want[fmt.Sprintf("%d/%s", ei, key)]++
			}
		}
	}
	gate := make(chan struct{})
	waits := make([]func(time.Duration), len(engines))
	for ei, eng := range engines {
		ei, eng := ei, eng
		waits[ei] = submitInOrder(t, eng, tasks, func(seq int) engine.Task {
			return engine.Task{Name: fmt.Sprintf("engine %d task %d", ei, seq), Keys: plans[ei][seq], Root: engine.NoTree(),
				Open: engine.Write(stores[ei].PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					select {
					case <-gate:
					case <-ctx.Done():
						return engine.Outcome{}, ctx.Err()
					}
					for _, key := range plans[ei][seq] {
						if _, err := tx.Exec(ctx, pg.Write(`insert into engine_order (k, engine_id, seq) values ($1, $2, $3)`, key.String(), ei, seq)); err != nil {
							return engine.Outcome{}, err
						}
					}
					return engine.Outcome{}, nil
				})}
		})
	}
	close(gate)
	for _, wait := range waits {
		wait(60 * time.Second)
	}
	rows, err := stores[0].Pool().Query(ctx, `select k, engine_id, seq from engine_order order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	last := make(map[string]int)
	got := make(map[string]int)
	for rows.Next() {
		var key string
		var ei, seq int
		if err := rows.Scan(&key, &ei, &seq); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("%d/%s", ei, key)
		if got[id] > 0 && seq <= last[id] {
			t.Fatalf("%s: task %d followed %d, seed %d", id, seq, last[id], seed)
		}
		last[id], got[id] = seq, got[id]+1
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for id, count := range want {
		if got[id] != count {
			t.Errorf("%s: %d rows, want %d", id, got[id], count)
		}
	}
}
