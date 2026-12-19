package bus

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A panic in a call the wait of BoundedOn and BoundedOnConnection runs on a goroutine of its own
// (boundedBeside) reaches the caller still waiting with the value the call panicked with, so a
// caller that recovers it reads that value rather than the process ending. The log the wait is
// handed carries the stack of the call's own goroutine at the panic, which the caller's own trace
// does not show: the wait logs it once at ERROR before it panics again. The call follows no
// connection (the zero connWatch), so only its answer, here its panic, ends the wait.
func TestABoundedBesideCallsPanicReachesItsCallerWithTheCallsStack(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	recovered := recoverFrom(func() {
		_, _, _ = boundedBeside(testwait.Context(t), func() *slog.Logger { return logger },
			func() connWatch { return connWatch{} }, panicsInABoundedBesideCall)
	})
	requireCarried(t, recovered, &logs, "panicsInABoundedBesideCall")
}

// A panic in a call Bounded waits for on a goroutine of its own reaches its caller as one in
// boundedBeside's call does: the caller recovers the value the call panicked with, once the stack
// of the call's goroutine is logged at ERROR. A call on no client's connection logs where
// slog.Default points (loggerOwning).
func TestABoundedCallsPanicReachesItsCallerWithTheCallsStack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which a wait on no client's
	// connection logs to.
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	recovered := recoverFrom(func() { _, _, _ = Bounded(testwait.Context(t), nil, panicsInABoundedCall) })
	requireCarried(t, recovered, &logs, "panicsInABoundedCall")
}

// Each bounded wait logs the panic that crosses it before raising the original value again.
func TestANestedBoundedCallsPanicIsLoggedAtEachWait(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	log := func() *slog.Logger { return logger }
	followsNone := func() connWatch { return connWatch{} }
	ctx := testwait.Context(t)
	recovered := recoverFrom(func() {
		_, _, _ = boundedBeside(ctx, log, followsNone, func() (int, error) {
			value, _, err := boundedBeside(ctx, log, followsNone, panicsInANestedBoundedCall)
			return value, err
		})
	})
	if recovered != carriedPanic {
		t.Fatalf("the caller recovered %v, want the original panic value", recovered)
	}
	const panicLine = "envoy nats a bounded call panicked"
	reported := logs.Lines(panicLine)
	if n := strings.Count(reported, panicLine); n != 2 || !strings.Contains(reported, "panicsInANestedBoundedCall") {
		t.Fatalf("the nested panic must be logged at both waits, including the call's stack:\n%s", reported)
	}
}

func TestAThreeLevelBoundedPanicKeepsItsValueAndLogsEachWait(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	log := func() *slog.Logger { return logger }
	followsNone := func() connWatch { return connWatch{} }
	original := &struct{ value string }{value: "original panic"}
	ctx := testwait.Context(t)
	recovered := recoverFrom(func() {
		_, _, _ = boundedBeside(ctx, log, followsNone, func() (int, error) {
			returned, _, err := boundedBeside(ctx, log, followsNone, func() (int, error) {
				inner, _, err := boundedBeside(ctx, log, followsNone, func() (int, error) {
					panic(original)
				})
				return inner, err
			})
			return returned, err
		})
	})
	if recovered != original {
		t.Fatalf("the caller recovered %v, want the original panic value %v", recovered, original)
	}
	const panicLine = "envoy nats a bounded call panicked"
	if lines := logs.Lines(panicLine); strings.Count(lines, panicLine) != 3 {
		t.Fatalf("the nested panic must be logged at all three waits:\n%s", lines)
	}
}

func TestABoundedCallCanRecoverTheOriginalInnerPanic(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	log := func() *slog.Logger { return logger }
	followsNone := func() connWatch { return connWatch{} }
	original := &struct{ value string }{value: "original panic"}
	intermediate := make(chan any, 1)
	ctx := testwait.Context(t)
	value, answered, err := boundedBeside(ctx, log, followsNone, func() (int, error) {
		intermediate <- recoverFrom(func() {
			_, _, _ = boundedBeside(ctx, log, followsNone, func() (int, error) {
				panic(original)
			})
		})
		return 7, nil
	})
	if err != nil || !answered || value != 7 {
		t.Fatalf("the outer call answered %d, %t, %v, want 7, true, nil", value, answered, err)
	}
	if got := <-intermediate; got != original {
		t.Fatalf("the intermediate caller recovered %v, want the original panic value %v", got, original)
	}
	const panicLine = "envoy nats a bounded call panicked"
	if lines := logs.Lines(panicLine); strings.Count(lines, panicLine) != 1 {
		t.Fatalf("the recovered inner panic must be logged once:\n%s", lines)
	}
}

// A panic in the call that lands after the wait's last look for a ready answer and before the
// wait leaves (boundedRun.leave) reaches the caller as well: leave reads the answer once more, so
// the panic is neither dropped with an abandoned call's answer nor left to end the process. The
// ctx's read on the wait's way out lets the call go on to its panic and waits until the panic is
// in the answer's channel (panicsAsTheWaitLeaves), so the panic lands in that moment on every run,
// for each way a wait leaves.
func TestAPanicAsABoundedWaitLeavesReachesItsCaller(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// atCtxEnd is a wait that leaves at ctx's end, its Done closed and its error
		// context.Canceled; otherwise it leaves at its connection's loss, under a ctx that never ends.
		atCtxEnd bool
		wait     func(ctx context.Context, call func() (int, error))
	}{
		{"BoundedOn's wait, at ctx's end", true, func(ctx context.Context, call func() (int, error)) {
			_, _, _ = boundedBeside(ctx, discardLog, func() connWatch { return connWatch{} }, call)
		}},
		{"BoundedOn's wait, at its connection's loss", false, func(ctx context.Context, call func() (int, error)) {
			// A zero Client holds no connection, so lostRequest reads the request lost once the
			// watch reads its closed event channel.
			changed := make(chan struct{})
			close(changed)
			watch := connWatch{client: &Client{}, conn: &nats.Conn{}, changed: changed}
			_, _, _ = boundedBeside(ctx, discardLog, func() connWatch { return watch }, call)
		}},
		{"Bounded, at ctx's end", true, func(ctx context.Context, call func() (int, error)) {
			_, _, _ = Bounded(ctx, nil, call)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// No shared wait: the ctx's own Done and Err end the wait; its Background bounds nothing.
				ctx := &panicsAsTheWaitLeaves{Context: context.Background(),
					done: make(chan struct{}), started: make(chan struct{}), release: make(chan struct{})}
				if row.atCtxEnd {
					close(ctx.done)
					ctx.end = context.Canceled
				}
				if recovered := recoverFrom(func() { row.wait(ctx, ctx.call) }); recovered != carriedPanic {
					t.Fatalf("the caller recovered %v, want the value the call panicked with", recovered)
				}
			})
		})
	}
}

// A panic of the call after its wait has ended without its answer, at ctx's end or at its
// connection's loss, has no caller left to reach: it ends the process from the call's own
// goroutine, the one startBounded started, rather than vanishing in the recover that carries an
// earlier panic to the caller. A panic that ends the process cannot be read from inside it, so
// each row reads it from a copy of the test binary that runs only that row.
func TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// leave runs the wait on call until it ends without call's answer, once call has started
		// (started), and returns the wait's error, which wraps want.
		leave func(call func() (int, error), started <-chan struct{}) error
		want  error
	}{
		{"at ctx's end", func(call func() (int, error), started <-chan struct{}) error {
			// No shared wait: the cancel once call has started is the row's subject; the copy's
			// -timeout is 30 s, so its give-up (testwait.GiveUpAt, 30 s before) is already due.
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				<-started
				cancel()
			}()
			_, _, err := boundedBeside(ctx, discardLog, func() connWatch { return connWatch{} }, call)
			return err
		}, context.Canceled},
		{"at its connection's loss", func(call func() (int, error), _ <-chan struct{}) error {
			// A zero Client holds no connection, so lostRequest reads the request lost once the
			// watch reads its closed event channel.
			changed := make(chan struct{})
			close(changed)
			watch := connWatch{client: &Client{}, conn: &nats.Conn{}, changed: changed}
			// No shared wait: only the loss may end this wait, so its ctx never ends.
			_, _, err := boundedBeside(context.Background(), discardLog, func() connWatch { return watch }, call)
			return err
		}, ErrRequestLostWithConnection},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if os.Getenv(latePanicChildEnv) == "" {
				test, rowName, _ := strings.Cut(t.Name(), "/")
				child := exec.Command(os.Args[0], "-test.run", "^"+test+"$/^"+rowName+"$", "-test.count=1", "-test.timeout=30s")
				child.Env = append(os.Environ(), latePanicChildEnv+"=1")
				output, err := child.CombinedOutput()
				var exited *exec.ExitError
				if !errors.As(err, &exited) ||
					!strings.Contains(string(output), "panic: "+latePanic) ||
					!strings.Contains(string(output), "created by github.com/sjawhar/envoy/internal/bus.startBounded") {
					t.Fatalf("the copy did not end at the call's late panic, on the goroutine startBounded started: %v\n%s", err, output)
				}
				return
			}
			started, release := make(chan struct{}), make(chan struct{})
			err := row.leave(func() (int, error) {
				close(started)
				<-release
				panic(latePanic)
			}, started)
			if !errors.Is(err, row.want) {
				t.Fatalf("the wait ended with %v, want %v", err, row.want)
			}
			close(release)
			// Only the call's panic ends this copy. A panic its goroutine swallowed leaves the copy
			// here until -test.timeout, whose panic the parent does not read as the call's.
			select {}
		})
	}
}

// requireCarried fails t unless the caller recovered the value the call panicked with and logs
// holds one ERROR line of the panic, carrying the stack of the call's goroutine, in which frame
// is the call.
func requireCarried(t *testing.T, recovered any, logs *logtest.Buffer, frame string) {
	t.Helper()
	if recovered != carriedPanic {
		t.Fatalf("the caller recovered %v, want the value the call panicked with", recovered)
	}
	const panicLine = "envoy nats a bounded call panicked"
	reported := logs.Lines(panicLine)
	if !strings.Contains(reported, frame) || !strings.Contains(reported, `"level":"ERROR"`) {
		t.Fatalf("the log does not carry the stack of the call's own goroutine at ERROR:\n%s", reported)
	}
	if n := strings.Count(reported, panicLine); n != 1 {
		t.Fatalf("the panic was logged %d times, want 1:\n%s", n, reported)
	}
}

// recoverFrom runs wait and returns what it panicked with, nil when it returned.
func recoverFrom(wait func()) (recovered any) {
	defer func() { recovered = recover() }()
	wait()
	return nil
}

// discardLog is the log of a wait whose lines no test reads.
func discardLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// panicsAsTheWaitLeaves is a ctx for a wait whose call (its call method) holds until the wait is
// on its way out, then panics. A wait reads Err once before it starts the call; its next read is
// the one it makes on its way out, after its last look for a ready answer and before it leaves
// (the err it hands boundedRun.leave). That read lets the call go on to its panic, waits until the
// call's goroutine has put the panic in the answer's channel and ended (synctest.Wait), and gives
// end. done is what Done gives. It implements AfterFunc, as neverEnds does, so
// context.WithCancelCause starts no goroutine of its own on it.
type panicsAsTheWaitLeaves struct {
	context.Context
	done, started, release chan struct{}
	end                    error
	reads                  atomic.Int32
	once                   sync.Once
}

func (c *panicsAsTheWaitLeaves) Done() <-chan struct{} { return c.done }

func (c *panicsAsTheWaitLeaves) Err() error {
	if c.reads.Add(1) == 1 {
		return nil
	}
	c.once.Do(func() {
		<-c.started
		close(c.release)
		synctest.Wait()
	})
	return c.end
}

func (c *panicsAsTheWaitLeaves) AfterFunc(func()) func() bool { return func() bool { return true } }

func (c *panicsAsTheWaitLeaves) call() (int, error) {
	close(c.started)
	<-c.release
	panic(carriedPanic)
}

// panicsInABoundedBesideCall and panicsInABoundedCall are the calls the rows bound, named so their
// frames can be read in the log.
func panicsInABoundedBesideCall() (int, error) {
	panic(carriedPanic)
}

func panicsInABoundedCall() (int, error) {
	panic(carriedPanic)
}

// panicsInANestedBoundedCall is the call the nested row's inner wait bounds, named so its frame
// can be read in the log.
func panicsInANestedBoundedCall() (int, error) {
	panic(carriedPanic)
}

// carriedPanic is what a call panics with while its wait runs.
const carriedPanic = "a bounded call panicked"

// latePanic is what the call of TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess panics
// with once its wait has ended.
const latePanic = "a bounded call panicked after its wait ended"

// latePanicChildEnv marks the copy of the test binary that
// TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess reads the late panic from: set, the
// test makes the panic instead of starting a copy.
const latePanicChildEnv = "ENVOY_BUS_LATE_PANIC_CHILD"
