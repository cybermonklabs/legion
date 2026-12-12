package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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

// A transaction opened outside the engine can still join a task on its chosen key.
func TestJoinedTaskOutsideAnEngineCanAcquireKeys(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table joined_control (v text not null)`)
	e := newEngine(t, engine.Config{Pool: st.PG()})
	err := st.PG().Write(context.Background(), func(ctx context.Context, _ pg.Tx) error {
		_, err := e.Submit(ctx, writeTask(st, "joined", engine.TreeRoot("A"), "joined_control", "ok", engine.Tree("A")))
		return err
	})
	if err != nil || count(t, st, `select count(*) from joined_control`) != 1 {
		t.Fatalf("join into a non-engine transaction: %v; want its write committed", err)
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
