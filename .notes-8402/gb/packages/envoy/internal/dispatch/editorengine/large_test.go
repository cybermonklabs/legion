//go:build editorengine

package editorengine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func padded(request string, size int) []byte {
	return []byte(request + strings.Repeat(" ", size-len(request)))
}

func large(request string) []byte { return padded(request, LargeRead) }

func neverEndingLargeCalls(t *testing.T, engine *Engine, ctx context.Context, calls int) <-chan error {
	t.Helper()
	ended := make(chan error, calls)
	for range calls {
		go func() {
			_, err := engine.Call(ctx, large("a call that never ends"))
			ended <- err
		}()
	}
	testwait.Eventually(t, "the large calls run in every place that they may take", func() bool {
		places := cap(engine.large)
		return len(engine.large) == places && len(engine.idle) == engine.Instances()-places
	})
	return ended
}

func everyPlaceIsFree(t *testing.T, engine *Engine) {
	t.Helper()
	testwait.Eventually(t, "every large call has given its place back", func() bool { return len(engine.large) == 0 })
	if idle := len(engine.idle); idle != engine.Instances() {
		t.Errorf("the large calls gave their places back, and %d of %d instances are idle", idle, engine.Instances())
	}
}

func TestASmallCallDoesNotWaitForLargeOnes(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 4, CPULimit: 2 * time.Second})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const calls = 7
	ended := neverEndingLargeCalls(t, engine, ctx, calls)
	for range 100 {
		if _, err := engine.Call(t.Context(), []byte("a warm-up")); err != nil {
			t.Fatal(err)
		}
		if len(ended) > 0 {
			t.Fatal("a small call waited until a large one ended")
		}
	}
	cancel()
	for range calls {
		if err := testwait.Receive(t, "the end of a large call whose context ended", ended); !errors.Is(err, context.Canceled) {
			t.Errorf("a large call whose context ended answers %v", err)
		}
	}
	everyPlaceIsFree(t, engine)
}

func TestAWriteIsLargeAtFourTimesTheSizeOfARead(t *testing.T) {
	t.Parallel()
	for _, of := range []struct {
		request string
		size    int
		large   bool
	}{
		{`{"op":"read","markdown":""}`, LargeRead - 1, false},
		{`{"op":"read","markdown":""}`, LargeRead, true},
		{`{"op":"edit blocks","blocks":[]}`, LargeRead, true},
		{`{"op":"write","doc":{}}`, LargeWrite - 1, false},
		{`{"op":"write","doc":{}}`, LargeWrite, true},
	} {
		if got := isLarge(padded(of.request, of.size)); got != of.large {
			t.Errorf("a request of %d bytes, %s, counts as large: %t", of.size, of.request, got)
		}
	}
}

func TestALargeCallThatWaitsEndsWithTheEngine(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 4})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := neverEndingLargeCalls(t, engine, ctx, 3)
	engine.Close()
	if err := testwait.Receive(t, "the end of the large call that waits", ended); !errors.Is(err, ErrClosed) {
		t.Errorf("a large call that waits while the engine closes answers %v", err)
	}
	cancel()
	for range 2 {
		if err := testwait.Receive(t, "the end of a large call that runs", ended); !errors.Is(err, context.Canceled) {
			t.Errorf("a large call whose context ended after the engine closed answers %v", err)
		}
	}
}

type panicsInTheCall struct{ context.Context }

func (panicsInTheCall) Value(any) any { panic("a fault of the caller") }

func TestACallThatPanicsGivesItsInstanceAndItsPlaceBack(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine := greedyEngine(t, Config{Instances: 2})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the call did not panic")
			}
		}()
		answer, err := engine.Call(panicsInTheCall{ctx}, large("a warm-up"))
		t.Errorf("a call with a context that panics answers %q, %v", answer, err)
	}()
	everyPlaceIsFree(t, engine)
	if answer, err := engine.Call(t.Context(), large("a warm-up")); answer != "warm" || err != nil {
		t.Errorf("the large call after the panic answers %q, %v", answer, err)
	}
}
