package engine_test

import (
	"context"
	"errors"
	"fmt"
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
