//go:build testhooks

package bus

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The read hands back the context's error before JS() can take the client's mutex. It can still
// read the stream after the mutex is released and a fresh call has a live context.
//
//nolint:paralleltest // it sets streamReadStepHook, which both bounded bus reads call.
func TestStreamExistsAnswersAtItsContextsEndWhileTheClientsMutexIsHeld(t *testing.T) {
	_, url := testnats.Start(t)
	client := connectForStreamRead(t, url)
	provisionStreamForRead(t, client)

	client.mu.Lock()
	release := sync.OnceFunc(client.mu.Unlock)
	defer release()
	atLookup := observeStreamReadStep(t, client, beforeStreamJS)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type result struct {
		exists bool
		err    error
	}
	answer := make(chan result, 1)
	go func() {
		exists, err := client.StreamExists(ctx)
		answer <- result{exists, err}
	}()
	testwait.Receive(t, "StreamExists to reach the JS lookup with a live context", atLookup)
	cancel()
	got := testwait.Receive(t, "StreamExists to answer before the client's mutex is released", answer)
	if got.exists || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("read with the mutex held = (%t, %v), want (false, context.Canceled)", got.exists, got.err)
	}

	release()
	if exists, err := client.StreamExists(testwait.Context(t)); !exists || err != nil {
		t.Fatalf("read after unlocking = (%t, %v), want (true, nil)", exists, err)
	}
}

// nats.go answers a request a forced reconnect or a close cut off in the same hold of its
// connection lock in which it reports the event. Such an answer on a running client is the
// request's loss, which the read's caller retries; on a stopped client it is
// nats.ErrConnectionClosed, which lasts. Each cut runs once in each order in which the read's wait
// can take the answer and the report (streamReadArm), with the read's reply withheld. A read whose
// running client's connection nats.go has closed before the read begins, which the client has not
// replaced, gets no report, and is the loss too. The stopped client's rows guard the rule against
// naming a stopped client's close a loss. A forced reconnect is what the bus's credential keeper
// does at each renewal (natscred).
//
//nolint:paralleltest // it sets streamReadStepHook, which both bounded bus reads call.
func TestAStreamReadCutOffByAForcedReconnectOrACloseAnswersTheLoss(t *testing.T) {
	forced := func(t *testing.T, client *Client) {
		if err := client.Connection().ForceReconnect(); err != nil {
			t.Fatalf("force the connection to reconnect: %v", err)
		}
	}
	closed := func(t *testing.T, client *Client) { client.Connection().Close() }
	stop := func(t *testing.T, client *Client) { client.Close() }
	for _, row := range []struct {
		name string
		arm  streamReadArm
		// cut cuts the read's request off once its reply is withheld.
		cut func(t *testing.T, client *Client)
		// before closes the client's connection, with every reconnect refused, before the read.
		before bool
		// stopped is a client stopped by the cut, whose close lasts.
		stopped bool
	}{
		{name: "a forced reconnect, the answer read first", arm: answerFirst, cut: forced},
		{name: "a forced reconnect, the report read first", arm: reportFirst, cut: forced},
		{name: "a close of a running client's connection, the answer read first", arm: answerFirst, cut: closed},
		{name: "a close of a running client's connection, the report read first", arm: reportFirst, cut: closed},
		{name: "a running client's connection closed before the read", before: true},
		{name: "a stopped client's close, the answer read first", arm: answerFirst, stopped: true, cut: stop},
		{name: "a stopped client's close, the report read first", arm: reportFirst, stopped: true, cut: stop},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			hold := testnats.StartReplyHold(t, url)
			t.Cleanup(hold.Restore)
			client := connectForStreamRead(t, hold.URL(), WithStreamSubjectsRefresh(time.Hour))
			provisionStreamForRead(t, client)
			ctx := testwait.Context(t)
			holdStreamReadArm(t, ctx, client, row.arm)

			if row.before {
				conn := client.Connection()
				hold.Cut()
				conn.Close()
				if client.Connection() != conn || !conn.IsClosed() {
					t.Fatal("the client replaced its closed connection before the read, though the hold refuses every reconnect")
				}
			}
			var held *testnats.HeldReplies
			if !row.before {
				held = hold.Hold(jsAPI("STREAM.INFO", Stream))
			}
			answer := make(chan error, 1)
			go func() {
				_, err := client.StreamExists(ctx)
				answer <- err
			}()
			if !row.before {
				testwait.Receive(t, "the hold to withhold the read's reply", held.Withheld())
				row.cut(t, client)
			}
			err, answered := testwait.Within(answer, streamLossWithin)
			if !answered {
				t.Fatalf("the read nats.go cut off did not answer within %s of the cut", streamLossWithin)
			}
			if row.stopped {
				if !errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrRequestLostWithConnection) {
					t.Fatalf("the read of a stopped client answered %v, want nats.ErrConnectionClosed, which lasts", err)
				}
				return
			}
			if !errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("the read nats.go cut off answered %v, want ErrRequestLostWithConnection, which its caller retries", err)
			}
		})
	}
}

// holdStreamReadArm sets streamReadStepHook, for client's stream read, to the order arm
// (streamReadArm), and restores the hook at the test's end. Each hold ends at ctx's end too.
func holdStreamReadArm(t *testing.T, ctx context.Context, client *Client, arm streamReadArm) {
	t.Helper()
	if arm == noArm {
		return
	}
	sent, release := make(chan struct{}), make(chan struct{})
	var sentOnce, releaseOnce sync.Once
	wait := func(ch <-chan struct{}) {
		select {
		case <-ch:
		case <-ctx.Done():
		}
	}
	hook := func(c *Client, at streamReadStep) {
		if c != client {
			return
		}
		switch at {
		case streamAnswered:
			sentOnce.Do(func() { close(sent) })
		case beforeStreamAnswerWait:
			if arm == answerFirst {
				wait(sent)
			}
		case beforeStreamAnswerSent:
			if arm == reportFirst {
				wait(release)
			}
		case afterStreamReport:
			if arm == reportFirst {
				releaseOnce.Do(func() { close(release) })
				wait(sent)
			}
		}
	}
	previous := streamReadStepHook.Swap(&hook)
	t.Cleanup(func() { streamReadStepHook.Store(previous) })
}

// Both locks AwaitConnected reads can outlast its context. Raising readFloor past the binary's
// deadline makes a wait through readWithin fail the row even if the floor would usually be short.
//
//nolint:paralleltest // it changes readFloor and sets the process-wide streamReadStepHook.
func TestAwaitConnectedAnswersFalseWhenItsContextEnds(t *testing.T) {
	floor := readFloor.Swap(math.MaxInt64)
	t.Cleanup(func() { readFloor.Store(floor) })

	for _, row := range []struct {
		name string
		step streamReadStep
		hold func(*testing.T) (*Client, func())
	}{
		{"client mutex", beforeConnectionChanged, func(t *testing.T) (*Client, func()) {
			_, url := testnats.Start(t)
			client := connectForStreamRead(t, url)
			client.mu.Lock()
			return client, client.mu.Unlock
		}},
		{"connection status", beforeConnected, func(t *testing.T) (*Client, func()) {
			_, url := testnats.Start(t)
			hold := testnats.StartHandshakeHold(t, url)
			client := connectForStreamRead(t, hold.URL(), WithConnectInBackground())
			testwait.Until(t, "the background client's first connection event to finish before holding the reconnect", func() (uint64, bool) {
				events := client.HookedConnectionEvents()
				return events, events > 0
			})
			hold.HoldReconnectUntilEnded(t, client.Connection())
			return client, hold.Release
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, unlock := row.hold(t)
			release := sync.OnceFunc(unlock)
			defer release()
			atRead := observeStreamReadStep(t, client, row.step)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answer := make(chan bool, 1)
			go func() { answer <- client.AwaitConnected(ctx) }()
			testwait.Receive(t, "AwaitConnected to reach the held lock with a live context", atRead)
			cancel()
			if testwait.Receive(t, "AwaitConnected to answer before the lock is released", answer) {
				t.Fatal("AwaitConnected reported a connection after its context ended")
			}
			release()
			if !client.AwaitConnected(testwait.Context(t)) {
				t.Fatal("AwaitConnected did not find the connection after the lock was released")
			}
		})
	}
}

// observeStreamReadStep signals the first time client reaches step. Other steps and later calls
// do not block the goroutine the hook runs on.
func observeStreamReadStep(t *testing.T, client *Client, step streamReadStep) <-chan struct{} {
	t.Helper()
	entered := make(chan struct{})
	notify := sync.OnceFunc(func() { close(entered) })
	hook := func(c *Client, at streamReadStep) {
		if c == client && at == step {
			notify()
		}
	}
	previous := streamReadStepHook.Swap(&hook)
	t.Cleanup(func() { streamReadStepHook.Store(previous) })
	return entered
}
