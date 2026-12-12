package engine_test

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func TestAloneRetriesAMovedRoute(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	var routes, bodies int
	done, err := engine.Alone().Submit(context.Background(), engine.Task{
		Name: "reroute", Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree(),
		Route: func(context.Context, pg.Tx) ([]engine.Key, error) {
			routes++
			return []engine.Key{engine.Tree("B")}, nil
		},
		Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) {
			bodies++
			return engine.Outcome{}, nil
		}),
	})
	if err != nil || !done.Ran || routes != 2 || bodies != 1 {
		t.Fatalf("Alone returned %+v, %v with %d route reads and %d body runs; want one reroute and one run", done, err, routes, bodies)
	}
}
