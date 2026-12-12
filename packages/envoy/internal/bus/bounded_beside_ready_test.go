package bus

import (
	"context"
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
			value, answered, err := boundedBeside(&endsAtFirstWait{Context: context.Background()},
				func() connWatch { return connWatch{} },
				func() (int, error) { return 7, nil })
			if !answered || err != nil || value != 7 {
				t.Fatalf("run %d: boundedBeside = %d, answered %t, %v; want the ready answer 7, answered, with no error", run, value, answered, err)
			}
		}
	})
}

// A call whose answer is the error its ctx ended with is not answered: answered false, with ctx's
// bare error, whichever of the answer and ctx's end the select takes. Such a call was handed ctx
// and ended because ctx did, as the store's claim read from the role bucket stream's leader does
// (store.Registry's roleClaimToWrite, KeyValue.ReadFromLeader): cmd/listener's
// TestAClaimWhoseRoleStoreStopsAnsweringIsAnsweredInsideTheBudget holds its refusal to `read role
// role-store-read's claim: context deadline exceeded` at the route's deadline, and in some runs
// it read `read role role-store-read's claim: read key role-store-read of KV bucket envoy_roles
// from its stream's leader: context deadline exceeded`. The ctx ends at the select's first pass,
// once the call has sent its answer (endsAtFirstWait), whose error is the one that ctx's Err then
// gives, in the leader read's wording. The control: a call's own error, ready as ctx ends, is
// answered with that error.
func TestBoundedBesideAnswersACallEndedByItsCtxAsTheCtxsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		answer   error
		answered bool
		value    int
		want     error
	}{
		{"the call's error is ctx's", fmt.Errorf("read key role-store-read of KV bucket envoy_roles from its stream's leader: %w", context.Canceled), false, 0, context.Canceled},
		{"control: the call's error is its own", nats.ErrTimeout, true, 7, nats.ErrTimeout},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				for run := range readyRuns {
					value, answered, err := boundedBeside(&endsAtFirstWait{Context: context.Background()},
						func() connWatch { return connWatch{} },
						func() (int, error) { return 7, row.answer })
					if answered != row.answered || err != row.want || value != row.value {
						t.Fatalf("run %d: boundedBeside = %d, answered %t, %v; want %d, answered %t, %v", run, value, answered, err, row.value, row.answered, row.want)
					}
				}
			})
		})
	}
}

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
			value, answered, err := boundedBeside(&neverEnds{Context: context.Background(), never: make(chan struct{})},
				func() connWatch { return watch },
				func() (int, error) { return 7, nil })
			if !answered || err != nil || value != 7 {
				t.Fatalf("run %d: boundedBeside = %d, answered %t, %v; want the ready answer 7, answered, with no error", run, value, answered, err)
			}
		}
	})
}
