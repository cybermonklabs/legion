package bus

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// M11 (INFRA-8447, t-callers; #4278's review rows 54 and 58): a panic in a call the wait of
// BoundedOn and BoundedOnConnection runs on a goroutine of its own (boundedBeside) reaches the
// caller still waiting with the value the call panicked with, so a caller that recovers it, as
// cistore's kvCall does for the bucket calls it makes through bus.KeyValue, reads that value
// rather than the process ending. The log carries the stack of the call's own goroutine at the
// panic, which the caller's own trace does not show: the wait logs it at ERROR before it panics
// again. The call follows no connection (the zero connWatch), so only its answer, here its panic,
// ends the wait.
//
// The control is the wait panicking again without the log: the value still arrives, the log holds
// no frame of the call, and the row fails at its read of the log. Without the carriage at all, the
// panic ends the test binary on the call's goroutine, and no row of it reports.
func TestABoundedBesideCallsPanicReachesItsCallerWithTheCallsStack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which the wait logs to.
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _, _ = boundedBeside(ctx, func() connWatch { return connWatch{} }, panicsInABoundedBesideCall)
	}()

	if recovered != "a bounded call panicked" {
		t.Fatalf("the caller recovered %v, want the value the call panicked with", recovered)
	}
	if logged := logs.String(); !strings.Contains(logged, "panicsInABoundedBesideCall") || !strings.Contains(logged, `"level":"ERROR"`) {
		t.Fatalf("the log does not carry the stack of the call's own goroutine at ERROR:\n%s", logged)
	}
}

// panicsInABoundedBesideCall is the call the row bounds, named so its frame can be read in the
// log.
func panicsInABoundedBesideCall() (int, error) {
	panic("a bounded call panicked")
}
