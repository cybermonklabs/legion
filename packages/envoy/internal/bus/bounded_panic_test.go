package bus

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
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

// A panic of the call after its wait has ended without its answer (here at ctx's end) has no
// caller left to reach: it ends the process from the call's own goroutine, the one boundedBeside
// started, rather than vanishing in the recover that carries an earlier panic to the caller. A
// panic that ends the process cannot be read from inside it, so the test reads it from a copy of
// the test binary that runs only this test.
func TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv(latePanicChildEnv) == "" {
		child := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$", "-test.count=1", "-test.timeout=30s")
		child.Env = append(os.Environ(), latePanicChildEnv+"=1")
		output, err := child.CombinedOutput()
		var exited *exec.ExitError
		if !errors.As(err, &exited) ||
			!strings.Contains(string(output), "panic: "+latePanic) ||
			!strings.Contains(string(output), "created by github.com/sjawhar/envoy/internal/bus.boundedBeside") {
			t.Fatalf("the copy did not end at the call's late panic, on the goroutine boundedBeside started: %v\n%s", err, output)
		}
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	started, release := make(chan struct{}), make(chan struct{})
	go func() {
		<-started
		cancel()
	}()
	_, answered, err := boundedBeside(ctx, func() connWatch { return connWatch{} }, func() (int, error) {
		close(started)
		<-release
		panic(latePanic)
	})
	if answered || !errors.Is(err, context.Canceled) {
		t.Fatalf("the wait answered %t with %v, want ctx's end", answered, err)
	}
	close(release)
	// Only the call's panic ends this copy. A panic its goroutine swallowed leaves the copy here until
	// -test.timeout, whose panic the parent does not read as the call's.
	select {}
}

// panicsInABoundedBesideCall is the call the row bounds, named so its frame can be read in the
// log.
func panicsInABoundedBesideCall() (int, error) {
	panic("a bounded call panicked")
}

// latePanic is what the call of TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess panics
// with once its wait has ended.
const latePanic = "a bounded call panicked after its wait ended"

// latePanicChildEnv marks the copy of the test binary that
// TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess reads the late panic from: set, the
// test makes the panic instead of starting a copy.
const latePanicChildEnv = "ENVOY_BUS_LATE_PANIC_CHILD"
