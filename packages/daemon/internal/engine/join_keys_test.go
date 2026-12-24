package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// An engine transaction may join only keys it already holds: in particular Global cannot silently
// acquire a tree key inside its transaction, and a second-level join cannot expand the key set.
func TestJoinedTaskCannotAcquireANewKey(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG()})
	var refused error
	_, err := e.Submit(context.Background(), engine.Task{
		Name: "global", Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
		Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			_, refused = e.Submit(ctx, engine.Task{Name: "tree", Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
				Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) { return engine.Outcome{}, nil })})
			return engine.Outcome{}, nil
		}),
	})
	if err != nil || !errors.Is(refused, engine.ErrInvalidTask) {
		t.Fatalf("outer = %v, joined = %v; want ErrInvalidTask for the extra key", err, refused)
	}
}

// Two tasks that hold different keys cannot join each other's key and deadlock at the database.
func TestJoinedTasksCannotTakeEachOthersKeys(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG(), Workers: 2})
	keys := []engine.Key{engine.Tree("A"), engine.Tree("B")}
	var barrier sync.WaitGroup
	barrier.Add(2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.Submit(context.Background(), engine.Task{Name: "outer", Keys: []engine.Key{keys[i]}, Root: engine.NoTree(),
				Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					barrier.Done()
					barrier.Wait()
					bounded, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
					defer cancel()
					_, inner := e.Submit(bounded, engine.Task{Name: "cross", Keys: []engine.Key{keys[1-i]}, Root: engine.NoTree(),
						Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) { return engine.Outcome{}, nil })})
					if !errors.Is(inner, engine.ErrInvalidTask) {
						t.Errorf("cross-key join returned %v, want ErrInvalidTask", inner)
					}
					return engine.Outcome{}, nil
				})})
			if err != nil {
				t.Errorf("outer task: %v", err)
			}
		}()
	}
	wg.Wait()
}

func TestJoinedTaskOutsideAnEngineCannotAcquireKeys(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	pool := testpg.ForProject(st.Pool())
	e := newEngine(t, engine.Config{Pool: st.PG()})
	for _, row := range []struct {
		name string
		run  func(context.Context, func(context.Context) error) error
	}{
		{"write", func(ctx context.Context, join func(context.Context) error) error {
			return st.PG().Write(ctx, func(ctx context.Context, _ pg.Tx) error { return join(ctx) })
		}},
		{"project barrier", func(ctx context.Context, join func(context.Context) error) error {
			return store.TransactScoped(ctx, pool, "join probe", treelock.Exclusive(),
				func(ctx context.Context, _ pgx.Tx) error { return join(ctx) })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, submitter := range []engine.Submitter{e, engine.Alone(nil)} {
				var joined error
				opened := false
				err := row.run(context.Background(), func(ctx context.Context) error {
					_, joined = submitter.Submit(ctx, task("joined", func(context.Context) error {
						opened = true
						return nil
					}, engine.Tree("A")))
					return nil
				})
				if err != nil || opened || !errors.Is(joined, engine.ErrInvalidTask) {
					t.Errorf("%T: outer error %v, joined error %v, opened %t; want ErrInvalidTask before opening", submitter, err, joined, opened)
				}
			}
		})
	}
}

// A second-level join may use any key held by the original task, even if its immediate caller
// named a smaller subset of those keys.
func TestNestedJoinedTaskUsesOriginalHeldKeys(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table joined_control (v text not null)`)
	e := newEngine(t, engine.Config{Pool: st.PG()})
	a, b := engine.Tree("A"), engine.Tree("B")
	_, err := e.Submit(context.Background(), engine.Task{Name: "outer", Keys: []engine.Key{a, b}, Root: engine.NoTree(),
		Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			_, err := e.Submit(ctx, engine.Task{Name: "middle", Keys: []engine.Key{a}, Root: engine.NoTree(),
				Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					_, err := e.Submit(ctx, writeTask(st, "inner", engine.NoTree(), "joined_control", "ok", b))
					return engine.Outcome{}, err
				})})
			return engine.Outcome{}, err
		})})
	if err != nil || count(t, st, `select count(*) from joined_control`) != 1 {
		t.Fatalf("nested join on an originally held key: %v; want its write committed", err)
	}
}

// Leaving the transaction for a worker does not release the enclosing task's keys.
func TestAWorkerSubmitInsideAJoinedTaskIsRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"direct", "joined"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storeRig(t, "")
			e := newEngine(t, engine.Config{Pool: st.PG()})
			key := engine.Tree("A")
			var nested error
			fromWorker := func(ctx context.Context) {
				bounded, cancel := context.WithTimeout(pg.ForConcurrentWorker(ctx), 2*time.Second)
				defer cancel()
				_, nested = e.Submit(bounded, task("from a worker", func(context.Context) error { return nil }, key))
			}
			_, err := e.Submit(context.Background(), engine.Task{Name: "outer", Keys: []engine.Key{key}, Root: engine.RootOf(key),
				Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					if name == "direct" {
						fromWorker(ctx)
						return engine.Outcome{}, nil
					}
					_, err := e.Submit(ctx, engine.Task{Name: "joined", Keys: []engine.Key{key}, Root: engine.RootOf(key),
						Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
							fromWorker(ctx)
							return engine.Outcome{}, nil
						})})
					return engine.Outcome{}, err
				})})
			if err != nil {
				t.Fatalf("the outer task: %v", err)
			}
			if !errors.Is(nested, engine.ErrSelfWait) {
				t.Fatalf("worker Submit on the held key returned %v, want ErrSelfWait", nested)
			}
		})
	}
}
