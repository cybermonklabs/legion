package bus

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// A panic in a call the wait of BoundedOn and BoundedOnConnection runs on a goroutine of its own
// (boundedBeside) reaches the caller still waiting with the value the call panicked with, so a
// caller that recovers it reads that value rather than the process ending. The log carries the
// stack of the call's own goroutine at the panic, which the caller's own trace does not show: the
// wait logs it once at ERROR before it panics again. The call follows no connection (the zero
// connWatch), so only its answer, here its panic, ends the wait.
func TestABoundedBesideCallsPanicReachesItsCallerWithTheCallsStack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which the wait logs to.
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	ctx := t.Context()

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _, _ = boundedBeside(ctx, func() connWatch { return connWatch{} }, panicsInABoundedBesideCall)
	}()

	if recovered != "a bounded call panicked" {
		t.Fatalf("the caller recovered %v, want the value the call panicked with", recovered)
	}
	const panicLine = "envoy a call bound to its connection's loss panicked"
	reported := logs.Lines(panicLine)
	if !strings.Contains(reported, "panicsInABoundedBesideCall") || !strings.Contains(reported, `"level":"ERROR"`) {
		t.Fatalf("the log does not carry the stack of the call's own goroutine at ERROR:\n%s", reported)
	}
	if n := strings.Count(reported, panicLine); n != 1 {
		t.Fatalf("the panic was logged %d times, want 1:\n%s", n, reported)
	}
}

// panicsInABoundedBesideCall is the call the row bounds, named so its frame can be read in the
// log.
func panicsInABoundedBesideCall() (int, error) {
	panic("a bounded call panicked")
}
