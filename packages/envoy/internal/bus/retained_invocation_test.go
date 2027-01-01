package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/logtest"
)

type retainedInvocationResult struct {
	value    int
	answered bool
	err      error
}

func waitForRetainedOwner(owner *duty.Work) <-chan struct{} {
	returned := make(chan struct{})
	go func() {
		owner.Wait()
		close(returned)
	}()
	return returned
}

func requireRetainedOwnerBlocked(t *testing.T, returned <-chan struct{}) {
	t.Helper()
	synctest.Wait()
	select {
	case <-returned:
		t.Fatal("the invocation owner finished while admitted work was still held")
	default:
	}
}

func requireRetainedOwnerReturned(t *testing.T, returned <-chan struct{}) {
	t.Helper()
	synctest.Wait()
	select {
	case <-returned:
	default:
		t.Fatal("the invocation owner did not finish after its admitted work returned")
	}
}

func TestARetainedInvocationKeepsItsOwnerBusyAfterCallerCutoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var owner duty.Work
		cutoff, cancel := context.WithCancel(context.Background())
		defer cancel()
		ended, end := context.WithCancel(context.Background())
		end()
		key := new(int)
		execution := context.WithValue(context.Background(), key, "execution value")
		started := make(chan context.Context, 1)
		reserved := make(chan error, 1)
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		returned := make(chan struct{})
		answers := make(chan retainedInvocationResult, 1)
		go func() {
			value, answered, err := BoundedRetained(cutoff, execution, &owner, func(ctx context.Context) (int, error) {
				defer close(returned)
				reserved <- owner.WaitContext(ended)
				started <- ctx
				<-release
				return 17, nil
			})
			answers <- retainedInvocationResult{value, answered, err}
		}()
		synctest.Wait()
		select {
		case err := <-reserved:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the call began with owner.WaitContext = %v, want a reservation already busy", err)
			}
		default:
			t.Fatal("the admitted invocation did not start")
		}
		ctx := <-started
		if got := ctx.Value(key); got != "execution value" {
			t.Fatalf("the invocation received execution value %v, want execution value", got)
		}
		cancel()
		synctest.Wait()
		select {
		case got := <-answers:
			if got.value != 0 || got.answered || !errors.Is(got.err, context.Canceled) {
				t.Fatalf("caller cutoff returned %+v, want 0, false, context.Canceled", got)
			}
		default:
			t.Fatal("the caller cutoff waited for the held invocation")
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("the caller cutoff ended the independent execution context: %v", err)
		}
		select {
		case <-returned:
			t.Fatal("the invocation returned before its release")
		default:
		}
		owner.Stop()
		waited := waitForRetainedOwner(&owner)
		requireRetainedOwnerBlocked(t, waited)
		unblock()
		requireRetainedOwnerReturned(t, waited)
		select {
		case <-returned:
		default:
			t.Fatal("the owner finished before the actual invocation returned")
		}
	})
}

func TestARetainedInvocationStartsRequestChildrenAfterRootStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var owner duty.Work
		cutoff, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		beginChild := make(chan struct{})
		allowChild := sync.OnceFunc(func() { close(beginChild) })
		defer allowChild()
		childStarted := make(chan struct{})
		childRelease := make(chan struct{})
		releaseChild := sync.OnceFunc(func() { close(childRelease) })
		defer releaseChild()
		childCancel := make(chan context.CancelFunc, 1)
		childAnswers := make(chan retainedInvocationResult, 1)
		returned := make(chan struct{})
		answers := make(chan retainedInvocationResult, 1)
		go func() {
			value, answered, err := BoundedRetained(cutoff, context.Background(), &owner, func(ctx context.Context) (int, error) {
				defer close(returned)
				close(started)
				<-beginChild
				request, cancelRequest := context.WithCancel(ctx)
				defer cancelRequest()
				childCancel <- cancelRequest
				value, answered, err := Bounded(request, nil, func() (int, error) {
					close(childStarted)
					<-childRelease
					return 23, nil
				})
				childAnswers <- retainedInvocationResult{value, answered, err}
				return 19, nil
			})
			answers <- retainedInvocationResult{value, answered, err}
		}()
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("the root invocation did not start")
		}
		cancel()
		synctest.Wait()
		select {
		case got := <-answers:
			if got.value != 0 || got.answered || !errors.Is(got.err, context.Canceled) {
				t.Fatalf("caller cutoff returned %+v, want 0, false, context.Canceled", got)
			}
		default:
			t.Fatal("the caller cutoff waited for an invocation that had not started its child")
		}
		owner.Stop()
		waited := waitForRetainedOwner(&owner)
		requireRetainedOwnerBlocked(t, waited)
		allowChild()
		synctest.Wait()
		select {
		case <-childStarted:
		default:
			t.Fatal("root Stop refused the already-admitted invocation's request-local child")
		}
		select {
		case cancelRequest := <-childCancel:
			cancelRequest()
		default:
			t.Fatal("the request-local child's cancellation was not available")
		}
		synctest.Wait()
		select {
		case got := <-childAnswers:
			if got.value != 0 || got.answered || !errors.Is(got.err, context.Canceled) {
				t.Fatalf("the bounded request returned %+v, want 0, false, context.Canceled", got)
			}
		default:
			t.Fatal("the bounded request waited for its held child after cancellation")
		}
		select {
		case <-returned:
		default:
			t.Fatal("the actual invocation did not return after its bounded request ended")
		}
		requireRetainedOwnerBlocked(t, waited)
		releaseChild()
		requireRetainedOwnerReturned(t, waited)
	})
}

func TestAStoppedInvocationOwnerRefusesWithoutCalling(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var owner duty.Work
		owner.Stop()
		cutoff, cancel := context.WithCancel(context.Background())
		defer cancel()
		called := make(chan struct{}, 1)
		value, answered, err := BoundedRetained(cutoff, context.Background(), &owner, func(context.Context) (int, error) {
			called <- struct{}{}
			return 29, nil
		})
		if value != 0 || answered || !errors.Is(err, ErrInvocationStopped) {
			t.Fatalf("the stopped invocation returned %d, %t, %v, want 0, false, ErrInvocationStopped", value, answered, err)
		}
		synctest.Wait()
		select {
		case <-called:
			t.Fatal("the stopped root executed the refused invocation")
		default:
		}
		requireRetainedOwnerReturned(t, waitForRetainedOwner(&owner))
	})
}

type retainedReadyCutoff struct {
	context.Context
	cancel context.CancelFunc
	reads  int
}

func (c *retainedReadyCutoff) Done() <-chan struct{} {
	c.reads++
	if c.reads == 2 {
		synctest.Wait()
		c.cancel()
	}
	return c.Context.Done()
}

func TestARetainedInvocationKeepsAnAnswerReadyAtCallerCutoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		answerErr := fmt.Errorf("the call's own refusal: %w", context.Canceled)
		for run := range readyRuns {
			var owner duty.Work
			ctx, cancel := context.WithCancel(context.Background())
			cutoff := &retainedReadyCutoff{Context: ctx, cancel: cancel}
			value, answered, err := BoundedRetained(cutoff, context.Background(), &owner, func(context.Context) (int, error) {
				return 31, answerErr
			})
			cancel()
			owner.Stop()
			owner.Wait()
			if value != 31 || !answered || err != answerErr {
				t.Fatalf("run %d: the ready answer returned %d, %t, %v, want 31, true, %v", run, value, answered, err, answerErr)
			}
		}
	})
}

//nolint:paralleltest // the invocation's panic is logged to the process default logger.
func TestARetainedInvocationForwardsAPanicAsItsCallerLeaves(t *testing.T) {
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	synctest.Test(t, func(t *testing.T) {
		var owner duty.Work
		cutoff := &panicsAsTheWaitLeaves{Context: context.Background(),
			done: make(chan struct{}), started: make(chan struct{}), release: make(chan struct{}), end: context.Canceled}
		close(cutoff.done)
		recovered := recoverFrom(func() {
			_, _, _ = BoundedRetained(cutoff, context.Background(), &owner, func(context.Context) (int, error) {
				return cutoff.call()
			})
		})
		owner.Stop()
		owner.Wait()
		if recovered != carriedPanic {
			t.Fatalf("the caller recovered %v, want the original panic value %v", recovered, carriedPanic)
		}
		records := logs.Records()
		if len(records) != 1 || records[0].Level != slog.LevelError {
			t.Fatalf("panic diagnostics = %v, want one ERROR record", records)
		}
		var reported, stack string
		records[0].Attrs(func(attribute slog.Attr) bool {
			switch attribute.Key {
			case "panic":
				reported = attribute.Value.String()
			case "stack":
				stack = attribute.Value.String()
			}
			return true
		})
		if reported != fmt.Sprint(carriedPanic) || !strings.Contains(stack, "(*panicsAsTheWaitLeaves).call") {
			t.Fatalf("panic=%q stack=%q, want the original panic and its invocation stack", reported, stack)
		}
	})
}
