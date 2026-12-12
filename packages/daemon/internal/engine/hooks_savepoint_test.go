package engine_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// A joined task whose savepoint rolls back must not retain a before-next hook in the outer task.
func TestBeforeNextHookOfRolledBackJoinedTaskDoesNotRun(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG()})
	key := engine.Tree("A")
	rejected := errors.New("roll back the joined task")
	var ran atomic.Bool
	_, err := e.Submit(context.Background(), engine.Task{
		Name: "outer", Keys: []engine.Key{key}, Root: engine.TreeRoot("A"),
		Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			_, innerErr := e.Submit(ctx, engine.Task{
				Name: "inner", Keys: []engine.Key{key}, Root: engine.TreeRoot("A"),
				Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					engine.OnCommitBeforeNext(ctx, func() { ran.Store(true) })
					return engine.Outcome{}, rejected
				}),
			})
			if !errors.Is(innerErr, rejected) {
				return engine.Outcome{}, fmt.Errorf("joined task returned %v, want %w", innerErr, rejected)
			}
			return engine.Outcome{}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ran.Load() {
		t.Fatal("the joined task rolled back, but its before-next hook ran at the outer commit")
	}
}

// Savepoint rollback discards only the hook registered in that savepoint, not hooks registered
// before or after it. Both typed savepoints and nested pool writes use the transaction's scope.
func TestBeforeNextHooksFollowSavepointRollback(t *testing.T) {
	t.Parallel()
	for _, nested := range []bool{false, true} {
		name := "typed savepoint"
		if nested {
			name = "nested write"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storeRig(t, "")
			e := newEngine(t, engine.Config{Pool: st.PG()})
			key := engine.Tree("A")
			rejected := errors.New("discard this savepoint")
			var hooks []string
			_, err := e.Submit(context.Background(), engine.Task{
				Name: "outer", Keys: []engine.Key{key}, Root: engine.TreeRoot("A"),
				Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					engine.OnCommitBeforeNext(ctx, func() { hooks = append(hooks, "before") })
					inside := func(ctx context.Context, _ pg.Tx) error {
						engine.OnCommitBeforeNext(ctx, func() { hooks = append(hooks, "rolled back") })
						return rejected
					}
					var err error
					if nested {
						err = st.PG().Write(ctx, inside)
					} else {
						err = tx.Savepoint(ctx, inside)
					}
					if !errors.Is(err, rejected) {
						return engine.Outcome{}, fmt.Errorf("savepoint returned %v, want %w", err, rejected)
					}
					engine.OnCommitBeforeNext(ctx, func() { hooks = append(hooks, "after") })
					return engine.Outcome{}, nil
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(hooks, []string{"before", "after"}) {
				t.Fatalf("committed hooks %v, want [before after]", hooks)
			}
		})
	}
}

func TestBeforeNextHookOfCommittedJoinedTaskRunsAfterOuterCommit(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG()})
	key := engine.Tree("A")
	var ran atomic.Bool
	_, err := e.Submit(context.Background(), engine.Task{Name: "outer", Keys: []engine.Key{key}, Root: engine.TreeRoot("A"),
		Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			_, innerErr := e.Submit(ctx, engine.Task{Name: "inner", Keys: []engine.Key{key}, Root: engine.TreeRoot("A"),
				Open: engine.Write(st.PG(), func(ctx context.Context, _ pg.Tx, _ engine.Turn) (engine.Outcome, error) {
					engine.OnCommitBeforeNext(ctx, func() { ran.Store(true) })
					return engine.Outcome{}, nil
				})})
			if innerErr != nil {
				return engine.Outcome{}, innerErr
			}
			if ran.Load() {
				return engine.Outcome{}, errors.New("joined hook ran before outer commit")
			}
			return engine.Outcome{}, nil
		})})
	if err != nil {
		t.Fatal(err)
	}
	if !ran.Load() {
		t.Fatal("the committed joined task's hook did not run")
	}
}
