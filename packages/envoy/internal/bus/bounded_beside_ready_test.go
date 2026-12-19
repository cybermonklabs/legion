package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go"
)

// readyRuns is how many times each row below runs boundedBeside. In a run where the answer and
// the other case are both ready, a select chooses between them at random, so boundedBeside without
// its read of a ready answer (ready) fails at least a quarter of the runs, and 200 runs leave it
// no real chance to pass.
const readyRuns = 200

// endsAtFirstWait is a ctx that has not ended when boundedBeside first reads it (Err), and that
// ends at the first pass of boundedBeside's select: its Done, which the select calls each time it
// is entered, waits until every other goroutine of the test's bubble is durably blocked or has
// exited (synctest.Wait), so the call's answer is in its channel, and then returns a closed
// channel. The answer and the end of ctx are then both ready as the select chooses.
type endsAtFirstWait struct {
	context.Context
	ended atomic.Bool
}

func (c *endsAtFirstWait) Done() <-chan struct{} {
	if c.ended.CompareAndSwap(false, true) {
		synctest.Wait()
	}
	closed := make(chan struct{})
	close(closed)
	return closed
}

func (c *endsAtFirstWait) Err() error {
	if c.ended.Load() {
		return context.Canceled
	}
	return nil
}

// A call whose answer is ready when its ctx ends is answered, as Bounded answers it: answered
// true, with the call's own value and error, and never ctx's error. The ctx ends at the select's
// first pass, once the call has sent its answer (endsAtFirstWait), and the watch follows no
// connection, so ctx's end and the answer are the cases left to choose between.
func TestBoundedBesideAnswersAnAnswerReadyWhenItsCtxEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for run := range readyRuns {
			// No shared wait: the ctx's own Done and Err end the wait; its Background bounds nothing.
			value, answered, err := boundedBeside(&endsAtFirstWait{Context: context.Background()}, discardLog,
				func() connWatch { return connWatch{} },
				func() (int, error) { return 7, nil })
			if !answered || err != nil || value != 7 {
				t.Fatalf("run %d: boundedBeside = %d, answered %t, %v; want the ready answer 7, answered, with no error", run, value, answered, err)
			}
		}
	})
}

// A call whose answer is the error its ctx ended with and nothing else is not answered: answered
// false, with ctx's bare error, whichever of the answer and ctx's end the select takes. Such a call
// was handed ctx and ended because ctx did, as the store's claim read from the role bucket stream's
// leader does (store.Registry's roleClaimToWrite, KeyValue.ReadFromLeader): cmd/listener's
// TestAClaimWhoseRoleStoreStopsAnsweringIsAnsweredInsideTheBudget holds its refusal to `read role
// role-store-read's claim: context deadline exceeded` at the route's deadline, and in some runs
// it read `read role role-store-read's claim: read key role-store-read of KV bucket envoy_roles
// from its stream's leader: context deadline exceeded`. The ctx ends at the select's first pass,
// once the call has sent its answer (endsAtFirstWait), and context.Canceled is the error its Err
// then gives. The controls: an answer that carries something of its own beside ctx's error - a
// failure of the call's own, ErrReconnecting as reconnectWaitEnded words it, or a type a caller
// reads with errors.As (typedEnd) - is answered with that error and keeps its class, and so is a
// call's own error.
func TestBoundedBesideAnswersACallEndedByItsCtxAsTheCtxsEnd(t *testing.T) {
	t.Parallel()
	leaderRead := fmt.Errorf("read key role-store-read of KV bucket envoy_roles from its stream's leader: %w", context.Canceled)
	permanent := errors.New("permanent call failure")
	ownFailure := fmt.Errorf("%w: %w", permanent, context.Canceled)
	reconnectEnded := fmt.Errorf("bus: %w: %w", ErrReconnecting, context.Canceled)
	for _, row := range []struct {
		name     string
		answer   error
		answered bool
		value    int
		want     error
		is       error
	}{
		{"the call's error is ctx's own", context.Canceled, false, 0, context.Canceled, nil},
		{"the call's error wraps ctx's alone", leaderRead, false, 0, context.Canceled, nil},
		{"control: the call's error is its own", nats.ErrTimeout, true, 7, nats.ErrTimeout, nil},
		{"control: the call's error wraps a failure of its own beside ctx's", ownFailure, true, 7, ownFailure, permanent},
		{"control: the call's error wraps ErrReconnecting beside ctx's", reconnectEnded, true, 7, reconnectEnded, ErrReconnecting},
		{"control: the call's error is a type of its own around ctx's", typedEnd{context.Canceled}, true, 7, typedEnd{context.Canceled}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				for run := range readyRuns {
					// No shared wait: the ctx's own Done and Err end the wait; its Background bounds nothing.
					value, answered, err := boundedBeside(&endsAtFirstWait{Context: context.Background()}, discardLog,
						func() connWatch { return connWatch{} },
						func() (int, error) { return 7, row.answer })
					if answered != row.answered || err != row.want || value != row.value {
						t.Fatalf("run %d: boundedBeside = %d, answered %t, %v; want %d, answered %t, %v", run, value, answered, err, row.value, row.answered, row.want)
					}
					if row.is != nil && !errors.Is(err, row.is) {
						t.Fatalf("run %d: boundedBeside's error %v is not %v", run, err, row.is)
					}
				}
			})
		})
	}
}

// typedEnd is an error of a type of its own that wraps ctx's error alone, as an error a caller
// reads with errors.As can.
type typedEnd struct{ err error }

func (e typedEnd) Error() string { return "typed: " + e.err.Error() }
func (e typedEnd) Unwrap() error { return e.err }

// neverEnds is a ctx that never ends and whose Done waits, at each call, until every other
// goroutine of the test's bubble is durably blocked or has exited (synctest.Wait): by then the
// call has sent its answer, and the watch's goroutine (connWatch.bound) has read the loss and
// ended its context. It implements AfterFunc, so context.WithCancelCause starts no goroutine of
// its own on it to wait for the end of a ctx that never ends.
type neverEnds struct {
	context.Context
	never chan struct{}
}

func (c *neverEnds) Done() <-chan struct{} {
	synctest.Wait()
	return c.never
}

func (c *neverEnds) AfterFunc(func()) func() bool { return func() bool { return true } }

// A call whose answer is ready when the loss of its connection is seen is answered: answered
// true, with the call's own value and error, and never ErrRequestLostWithConnection. The watch
// follows a connection its client no longer holds (a zero Client holds none, so lostRequest
// reads the request lost) and whose event channel has already closed, and the ctx never ends
// and waits at each pass until both the answer and the loss are ready (neverEnds).
func TestBoundedBesideAnswersAnAnswerReadyWhenItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for run := range readyRuns {
			changed := make(chan struct{})
			close(changed)
			watch := connWatch{client: &Client{}, conn: &nats.Conn{}, changed: changed}
			// No shared wait: the ctx never ends, so only the loss or the answer ends the wait.
			value, answered, err := boundedBeside(&neverEnds{Context: context.Background(), never: make(chan struct{})}, discardLog,
				func() connWatch { return watch },
				func() (int, error) { return 7, nil })
			if !answered || err != nil || value != 7 {
				t.Fatalf("run %d: boundedBeside = %d, answered %t, %v; want the ready answer 7, answered, with no error", run, value, answered, err)
			}
		}
	})
}
