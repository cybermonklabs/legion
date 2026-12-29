package engine_test

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/engine"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func resyncRig(t *testing.T) *store.Store {
	t.Helper()
	return storeRig(t, `create table wanted (key text primary key, value text not null);
		create table done (key text primary key, value text not null);
		insert into wanted values ('A', 'a1'), ('B', 'b1'), ('C/x', 'c1')`)
}

func rows(t *testing.T, st *store.Store, table string) map[string]string {
	t.Helper()
	got := map[string]string{}
	rows, err := st.Pool().Query(context.Background(), "select key, value from "+pgx.Identifier{table}.Sanitize())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		got[key] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// The same Live and Reconcile functions drive both arms. The control drops one live key and must
// copy the other two but never that key, also in a whole round after it copied them; the treatment
// copies all three after a lost event.
//
//nolint:paralleltest // The one-second resync bound can be missed under parallel test load.
func TestALostEventIsDecidedAtTheNextResync(t *testing.T) {
	treatment, control := resyncRig(t), resyncRig(t)
	makeResync := func(st *store.Store, e *engine.Engine, omit string, rounds *atomic.Int32) engine.Resync {
		names := map[engine.Key]string{}
		return engine.Resync{
			Name: "copy", Every: 100 * time.Millisecond,
			Live: func(ctx context.Context) ([]engine.Key, error) {
				rounds.Add(1)
				rows, err := st.Pool().Query(ctx, `select key from wanted order by key`)
				if err != nil {
					return nil, err
				}
				found, err := pgx.CollectRows(rows, pgx.RowTo[string])
				var keys []engine.Key
				for _, name := range found {
					if name == omit {
						continue
					}
					key := engine.Tree(name)
					keys = append(keys, key)
					names[key] = name
				}
				return keys, err
			},
			Reconcile: func(ctx context.Context, key engine.Key, _ time.Time) error {
				name := names[key]
				_, err := e.Submit(ctx, engine.Task{Name: "copy", Keys: []engine.Key{key}, Root: engine.RootOf(key),
					Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
						_, err := tx.Exec(ctx, pg.Write(`insert into done (key, value) select key, value from wanted where key = $1 on conflict (key) do update set value = excluded.value`, name))
						return engine.Outcome{}, err
					})})
				return err
			},
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var controlRounds atomic.Int32
	for _, arm := range []struct {
		st     *store.Store
		omit   string
		rounds *atomic.Int32
	}{{treatment, "", new(atomic.Int32)}, {control, "C/x", &controlRounds}} {
		e := newEngine(t, engine.Config{Pool: arm.st.PG()})
		wg.Add(1)
		go func() { defer wg.Done(); e.Resync(ctx, makeResync(arm.st, e, arm.omit, arm.rounds)) }()
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
	want := rows(t, treatment, "wanted")
	testwait.WithinPolling(t, time.Second, 20*time.Millisecond, "resync copies all wanted values", func() bool { return maps.Equal(rows(t, treatment, "done"), want) })
	testwait.WithinPolling(t, time.Second, 20*time.Millisecond, "the control copies its two live keys", func() bool { return len(rows(t, control, "done")) == 2 })
	// Rounds run one at a time and each begins with Live: once Live has begun two more, a whole
	// round began and ended after the control held its two keys.
	seen := controlRounds.Load()
	testwait.Eventually(t, "the control's resync runs a whole round more", func() bool { return controlRounds.Load() >= seen+2 })
	if got := rows(t, control, "done"); len(got) != 2 || got["A"] != "a1" || got["B"] != "b1" || got["C/x"] != "" {
		t.Fatalf("the control copied %v, want A and B only", got)
	}
}
