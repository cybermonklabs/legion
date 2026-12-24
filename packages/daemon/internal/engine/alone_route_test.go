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
	done, err := engine.Alone(nil).Submit(context.Background(), engine.Task{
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

// A fact applied by the no-queue submitter uses the same connection class as a queued fact.
func TestAloneUsesTheFactsConnectionClass(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	var inFacts int64
	const kind engine.Kind = "test.alone"
	_, err := engine.Alone(finalFactOwners(t, kind)).Submit(context.Background(), engine.Task{
		Name: "alone", Keys: []engine.Key{engine.Global()}, Root: engine.AllTrees(),
		Fact: &engine.FactMark{Kind: kind, Repeat: engine.Final, Source: "test", EventID: "class"},
		Open: engine.Write(st.PG(), func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) {
			inFacts = st.PG().ClassCounts()[pg.ClassFacts].InUse
			return engine.Outcome{}, nil
		}),
	})
	if err != nil || inFacts != 1 {
		t.Fatalf("Alone returned %v with %d connections in use in class %q, want its one", err, inFacts, pg.ClassFacts)
	}
}
