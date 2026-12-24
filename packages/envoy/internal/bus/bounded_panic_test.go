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

func TestABoundedBesideCallsPanicReachesItsCallerWithTheCallsStack(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	recovered := recoverFrom(func() {
		_, _, _ = boundedBeside(t.Context(), func() *slog.Logger { return logger }, connWatch{},
			func() connWatch { return connWatch{} }, panicsInABoundedBesideCall)
	})
	requireCarried(t, recovered, &logs, "panicsInABoundedBesideCall")
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which a wait on no client's connection logs to.
func TestABoundedCallsPanicReachesItsCallerWithTheCallsStack(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	recovered := recoverFrom(func() { _, _, _ = Bounded(t.Context(), nil, panicsInABoundedCall) })
	requireCarried(t, recovered, &logs, "panicsInABoundedCall")
}

func TestAThreeLevelBoundedPanicKeepsItsValueAndLogsEachWait(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	log := func() *slog.Logger { return logger }
	followsNone := func() connWatch { return connWatch{} }
	original := &struct{ value string }{value: "original panic"}
	recovered := recoverFrom(func() {
		_, _, _ = boundedBeside(t.Context(), log, connWatch{}, followsNone, func() (int, error) {
			returned, _, err := boundedBeside(t.Context(), log, connWatch{}, followsNone, func() (int, error) {
				inner, _, err := boundedBeside(t.Context(), log, connWatch{}, followsNone, func() (int, error) {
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
	value, answered, err := boundedBeside(t.Context(), log, connWatch{}, followsNone, func() (int, error) {
		intermediate <- recoverFrom(func() {
			_, _, _ = boundedBeside(t.Context(), log, connWatch{}, followsNone, func() (int, error) {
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

func TestAPanicAsABoundedWaitLeavesReachesItsCaller(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		atCtxEnd bool
		wait     func(ctx context.Context, call func() (int, error))
	}{
		{"BoundedOn's wait, at ctx's end", true, func(ctx context.Context, call func() (int, error)) {
			_, _, _ = boundedBeside(ctx, discardLog, connWatch{}, func() connWatch { return connWatch{} }, call)
		}},
		{"BoundedOn's wait, at its connection's loss", false, func(ctx context.Context, call func() (int, error)) {
			changed := make(chan struct{})
			close(changed)
			watch := connWatch{client: &Client{}, conn: &nats.Conn{}, changed: changed}
			_, _, _ = boundedBeside(ctx, discardLog, connWatch{}, func() connWatch { return watch }, call)
		}},
		{"Bounded, at ctx's end", true, func(ctx context.Context, call func() (int, error)) {
			_, _, _ = Bounded(ctx, nil, call)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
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

func TestABoundedBesideCallsPanicAfterItsWaitEndedEndsTheProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		leave func(call func() (int, error), started <-chan struct{}) error
		want  error
	}{
		{"at ctx's end", func(call func() (int, error), started <-chan struct{}) error {
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				<-started
				cancel()
			}()
			_, _, err := boundedBeside(ctx, discardLog, connWatch{}, func() connWatch { return connWatch{} }, call)
			return err
		}, context.Canceled},
		{"at its connection's loss", func(call func() (int, error), _ <-chan struct{}) error {
			changed := make(chan struct{})
			close(changed)
			watch := connWatch{client: &Client{}, conn: &nats.Conn{}, changed: changed}
			_, _, err := boundedBeside(context.Background(), discardLog, connWatch{}, func() connWatch { return watch }, call)
			return err
		}, ErrRequestLostWithConnection},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if os.Getenv(latePanicChildEnv) == "" {
				test, rowName, _ := strings.Cut(t.Name(), "/")
				// Guard 0: the copy takes no -timeout of its own, so only the call's late panic
				// ends it before this test's give-up, where RunChild kills it.
				stdout, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^"+test+"$/^"+rowName+"$", latePanicChildEnv+"=1")
				output := stdout + stderr
				var exited *exec.ExitError
				if !errors.As(err, &exited) ||
					!strings.Contains(output, "panic: "+latePanic) ||
					!strings.Contains(output, "created by github.com/sjawhar/envoy/internal/bus.startBounded") {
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
			select {}
		})
	}
}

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

func recoverFrom(wait func()) (recovered any) {
	defer func() { recovered = recover() }()
	wait()
	return nil
}

func discardLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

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

func panicsInABoundedBesideCall() (int, error) {
	panic(carriedPanic)
}

func panicsInABoundedCall() (int, error) {
	panic(carriedPanic)
}

const carriedPanic = "a bounded call panicked"

const latePanic = "a bounded call panicked after its wait ended"

const latePanicChildEnv = "ENVOY_BUS_LATE_PANIC_CHILD"
