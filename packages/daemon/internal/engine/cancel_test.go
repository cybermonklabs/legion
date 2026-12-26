package engine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
)

// A context canceled before Submit must never call Open, even when a queue place is immediately
// available and both select cases are ready.
func TestCanceledSubmitNeverOpensTask(t *testing.T) {
	t.Parallel()
	e := newEngine(t, engine.Config{Workers: 1, QueueBound: 1})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, submitter := range map[string]engine.Submitter{"engine": e, "alone": engine.Alone(nil)} {
		for i := range 128 {
			opened := false
			_, err := submitter.Submit(ctx, task("canceled", func(context.Context) error { opened = true; return nil }, engine.Tree("A")))
			if opened || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s attempt %d: opened %t, error %v; want context.Canceled without opening", name, i, opened, err)
			}
		}
	}
	if s := e.Series(); s.QueuedTasks != 0 || s.Tasks != 0 {
		t.Fatalf("canceled submissions entered the scheduler: %+v", s)
	}
}
