package engine_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// resyncRig is a database clone with a table of wanted values written by no task, and a table the
// tasks copy them into.
func resyncRig(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_engine_resync")
	if _, err := pool.Exec(context.Background(), `create table wanted (key text primary key, value text not null);
		create table done (key text primary key, value text not null);
		insert into wanted values ('A', 'a1'), ('B', 'b1'), ('C/x', 'c1')`); err != nil {
		t.Fatal(err)
	}
	return pool
}

// rows is a table's key and value pairs.
func rows(t *testing.T, pool *pgxpool.Pool, table string) map[string]string {
	t.Helper()
	got := map[string]string{}
	rows, err := pool.Query(context.Background(), "select key, value from "+pgx.Identifier{table}.Sanitize())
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

// Wanted values that no task was ever submitted for — a lost event — are decided at the next
// resync: each round's Live reads the keys from committed state and Reconcile submits the task
// that copies each key's value. Without the resync nothing copies them.
func TestALostEventIsDecidedAtTheNextResync(t *testing.T) {
	// Not parallel: it holds a one-second bound on a 100 ms resync that the parallel tests' load could make it miss.
	resynced, idle := resyncRig(t), resyncRig(t)
	resync := func(pool *pgxpool.Pool, e *engine.Engine) engine.Resync {
		// names is each live key's row; Live writes it and Reconcile reads it on the one goroutine
		// a resync's rounds run on.
		names := map[engine.Key]string{}
		return engine.Resync{
			Name:  "copy",
			Every: 100 * time.Millisecond,
			Live: func(ctx context.Context) ([]engine.Key, error) {
				rows, err := pool.Query(ctx, `select key from wanted order by key`)
				if err != nil {
					return nil, err
				}
				found, err := pgx.CollectRows(rows, pgx.RowTo[string])
				keys := make([]engine.Key, len(found))
				for i, name := range found {
					keys[i] = engine.Tree(name)
					names[keys[i]] = name
				}
				return keys, err
			},
			Reconcile: func(ctx context.Context, key engine.Key, _ time.Time) error {
				name := names[key]
				_, err := e.Submit(ctx, engine.Task{
					Name: "copy " + key.String(), Keys: []engine.Key{key}, Root: engine.RootOf(key),
					Open: func(ctx context.Context) error {
						return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
							_, err := tx.Exec(ctx, `insert into done (key, value) select key, value from wanted where key = $1
								on conflict (key) do update set value = excluded.value`, name)
							return err
						})
					},
				})
				return err
			},
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	e := newEngine(t, engine.Config{})
	go e.Resync(ctx, resync(resynced, e))
	want := rows(t, resynced, "wanted")
	testwait.WithinPolling(t, time.Second, 20*time.Millisecond, "the resync copies every wanted value", func() bool {
		return maps.Equal(rows(t, resynced, "done"), want)
	})
	time.Sleep(time.Second)
	if got := rows(t, idle, "done"); len(got) != 0 {
		t.Fatalf("with no resync, done holds %v after one second, want nothing", got)
	}
}
