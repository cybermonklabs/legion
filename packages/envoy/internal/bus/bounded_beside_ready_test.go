package bus

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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

// EndedWith answers ctx's error alone, the very value ctx.Err() answers, for a call that ended at
// its ctx's end, and every other error as it is, so a caller names a read its ctx ended the same
// way whichever of boundedBeside's wait and the read saw ctx end first
// (TestBoundedBesideAnswersAnAnswerReadyWhenItsCtxEnds). Each row fails under one wrong rule:
//   - a leader read whose error is ctx's under the read's own words, ctx's deadline passed: an
//     EndedWith that answers err as it is, which leaves the text to whichever goroutine saw ctx
//     end first, or one that wraps ctx's error rather than answering it alone;
//   - a reconnect that carries ctx's error under the read's words (namedOn's reconnectingSend): one
//     with no ErrReconnecting exclusion, which drops why the call ended;
//   - a read that ended at a deadline of its own under a ctx still live (leaderMessage's bound for a
//     ctx with no deadline): one that matches a context error by its kind, context.DeadlineExceeded,
//     rather than by ctx's own end;
//   - the same read under a ctx cancelled since: one that renames any context error once ctx has
//     ended, rather than only the error ctx ended with;
//   - no error under an ended ctx: one that answers ctx's error whenever ctx has ended, without
//     asking whether err carries it.
func TestEndedWithAnswersCtxsErrorAloneOnlyForACallItsCtxEnded(t *testing.T) {
	t.Parallel()
	passed, cancelPassed := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelPassed()
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	leaderRead := func(err error) error {
		return fmt.Errorf("read key role-x of KV bucket envoy_roles from its stream's leader: %w", err)
	}
	ended := leaderRead(passed.Err())
	reconnect := leaderRead(reconnectingSend{refusal: passed.Err()})
	ownDeadline := leaderRead(context.DeadlineExceeded)
	for _, row := range []struct {
		name string
		ctx  context.Context
		err  error
		want error
	}{
		{"a leader read ctx's deadline ended", passed, ended, passed.Err()},
		{"a reconnect that carries ctx's error", passed, reconnect, reconnect},
		{"a read's own deadline under a live ctx", live, ownDeadline, ownDeadline},
		{"a read's own deadline under a ctx cancelled since", cancelled, ownDeadline, ownDeadline},
		{"no error under an ended ctx", passed, nil, nil},
	} {
		if got := EndedWith(row.ctx, row.err); got != row.want {
			t.Errorf("%s: EndedWith(ctx whose Err is %v, %v) = %v, want %v", row.name, row.ctx.Err(), row.err, got, row.want)
		}
	}
}

// Abandoned reports a call as abandoned where the wait did not answer it or where its own error is
// its ctx's end (EndedWith), and returns the error as EndedWith names it. Each row fails under one
// wrong rule:
//   - an answered call with no error under a live ctx: an Abandoned that drops err != nil, under
//     which nil equals the live ctx's nil Err and every call that answered is refused;
//   - a wait lost with its connection under a live ctx (answered false): one that ignores answered
//     and asks only whether err is ctx's end;
//   - a leader read whose own error is ctx's, ctx's deadline passed: one that skips EndedWith, under
//     which the read's own words never equal ctx.Err();
//   - an answered read's own refusal under an ended ctx: one that reports every call abandoned once
//     ctx has ended, rather than only a call ctx ended;
//   - a reconnect that carries ctx's error, answered: one that asks errors.Is(err, ctx.Err()) in
//     place of EndedWith, which drops why the call ended.
func TestAbandonedReportsOnlyAnUnansweredCallOrOneItsCtxEnded(t *testing.T) {
	t.Parallel()
	passed, cancelPassed := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelPassed()
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	leaderRead := func(err error) error {
		return fmt.Errorf("read key role-x of KV bucket envoy_roles from its stream's leader: %w", err)
	}
	lost := fmt.Errorf("bus: a JetStream call: %w", ErrRequestLostWithConnection)
	ended := leaderRead(passed.Err())
	reconnect := leaderRead(reconnectingSend{refusal: passed.Err()})
	for _, row := range []struct {
		name          string
		ctx           context.Context
		answered      bool
		err           error
		wantAbandoned bool
		wantErr       error
	}{
		{"an answered call with no error under a live ctx", live, true, nil, false, nil},
		{"a wait lost with its connection under a live ctx", live, false, lost, true, lost},
		{"a leader read ctx's deadline ended", passed, true, ended, true, passed.Err()},
		{"an answered read's own refusal under an ended ctx", passed, true, nats.ErrKeyNotFound, false, nats.ErrKeyNotFound},
		{"an answered reconnect that carries ctx's error", passed, true, reconnect, false, reconnect},
	} {
		abandoned, err := Abandoned(row.ctx, row.answered, row.err)
		if abandoned != row.wantAbandoned || err != row.wantErr {
			t.Errorf("%s: Abandoned(ctx whose Err is %v, answered %t, %v) = %t, %v; want %t, %v", row.name, row.ctx.Err(), row.answered, row.err, abandoned, err, row.wantAbandoned, row.wantErr)
		}
	}
}
