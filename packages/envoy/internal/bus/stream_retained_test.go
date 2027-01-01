//go:build testhooks

package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it sets the process-wide streamReadStepHook.
func TestRetainRequestsJoinsCanceledStreamHelpers(t *testing.T) {
	streamExists := func(ctx context.Context, client *Client) (bool, error) {
		return client.StreamExists(ctx)
	}
	for _, row := range []struct {
		name    string
		step    streamReadStep
		frame   string
		call    func(context.Context, *Client) (bool, error)
		wantErr error
	}{
		{"stream_JS_lookup", beforeStreamJS, "(*Client).StreamExists.func", streamExists, context.Canceled},
		{"stream_info_answer", beforeStreamAnswerSent, "(*Client).streamReadWatch.func", streamExists, context.Canceled},
		{"connection_waiter", beforeConnectionChanged, "(*Client).AwaitConnected.func", func(ctx context.Context, client *Client) (bool, error) {
			return client.AwaitConnected(ctx), nil
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			client := connectForStreamRead(t, url, WithStreamSubjectsRefresh(time.Hour))
			if row.step != beforeConnectionChanged {
				provisionStreamForRead(t, client)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			held := make(chan uint64, 1)
			outer := make(chan uint64, 1)
			hook := func(c *Client, at streamReadStep) {
				if c != client {
					return
				}
				if at == beforeStreamJS && row.step == beforeStreamAnswerSent {
					outer <- goroutinetest.ID()
				}
				if at == row.step {
					held <- goroutinetest.ID()
					<-resume
				}
			}
			previous := streamReadStepHook.Swap(&hook)
			t.Cleanup(func() { streamReadStepHook.Store(previous) })

			type result struct {
				value bool
				err   error
			}
			answers := make(chan result, 1)
			invocations := make(chan uint64, 1)
			returned := make(chan struct{})
			var owner duty.Work
			if !owner.Go(func() {
				defer close(returned)
				invocations <- goroutinetest.ID()
				RetainRequests(ctx, func(ctx context.Context) {
					value, err := row.call(ctx, client)
					answers <- result{value, err}
				})
			}) {
				t.Fatal("the fresh invocation owner refused the scoped call")
			}
			t.Cleanup(func() {
				cancel()
				release()
				owner.Stop()
				testwait.ReceiveInCleanup(t, "the scoped invocation to return after releasing its helper", returned)
			})
			invocation := testwait.Receive(t, "the actual retained invocation to start", invocations)
			helper := testwait.Receive(t, "the real bus helper to reach its held stage", held)
			testwait.Until(t, "the actual helper to block at its held stage", func() (string, bool) {
				trace, live := goroutinetest.Trace(helper)
				header, _, _ := strings.Cut(trace, "\n")
				return trace, live && strings.Contains(header, "[chan receive") && strings.Contains(trace, row.frame)
			})

			cancel()
			got, answered := testwait.Within(answers, streamLossWithin)
			if !answered {
				t.Fatalf("the ordinary caller did not answer within %s of cancellation while its actual helper was held", streamLossWithin)
			}
			if got.value || !errors.Is(got.err, row.wantErr) {
				t.Errorf("the canceled caller returned (%t, %v), want (false, %v)", got.value, got.err, row.wantErr)
			}
			if row.step == beforeStreamAnswerSent {
				lookup := testwait.Receive(t, "the outer StreamExists helper's identity", outer)
				testwait.Eventually(t, "the outer StreamExists helper to return while its StreamInfo child stays held", func() bool {
					return !goroutinetest.Live(lookup)
				})
			}
			owner.Stop()
			testwait.Until(t, "the actual invocation to reach its scoped child join or return", func() (string, bool) {
				trace, live := goroutinetest.Trace(invocation)
				return trace, !live || strings.Contains(trace, "/bus.RetainRequests(") && strings.Contains(trace, "sync.(*WaitGroup).Wait(")
			})
			if err := owner.WaitContext(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("the scoped owner forgot the held helper after the caller answered: WaitContext = %v, want context.Canceled while busy", err)
			}
			waiter, waited := callExitClose(t, owner.Wait)
			t.Cleanup(func() {
				cancel()
				release()
				testwait.ReceiveInCleanup(t, "the canonical owner Wait to return after releasing the helper", waited)
			})
			testwait.Until(t, "the canonical owner Wait to block or return", func() (string, bool) {
				select {
				case <-waited:
					t.Error("the canonical owner Wait returned while the actual bus helper was still held")
					return "returned before helper release", true
				default:
				}
				trace, live := goroutinetest.Trace(waiter)
				header, _, _ := strings.Cut(trace, "\n")
				blocked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
				return trace, live && blocked && strings.Contains(trace, "/duty.(*Work).Wait(")
			})
			trace, live := goroutinetest.Trace(helper)
			header, _, _ := strings.Cut(trace, "\n")
			if !live || !strings.Contains(header, "[chan receive") || !strings.Contains(trace, row.frame) {
				t.Errorf("the actual bus helper left its held stage before release:\n%s", trace)
			}

			release()
			testwait.Eventually(t, "the exact held bus helper to return after release", func() bool {
				return !goroutinetest.Live(helper)
			})
			testwait.Eventually(t, "the actual retained invocation to return after its child", func() bool {
				return !goroutinetest.Live(invocation)
			})
			testwait.Receive(t, "the canonical owner Wait to return after its helper", waited)
			if err := owner.WaitContext(ctx); err != nil {
				t.Errorf("the scoped owner stayed busy after its actual helper returned: %v", err)
			}
		})
	}
}

//nolint:paralleltest // it sets the process-wide streamReadStepHook.
func TestRetainRequestsReturnsAfterStreamListenerCleanupWhileTheWriterRemainsHeld(t *testing.T) {
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	client := connectForStreamRead(t, hold.URL(), WithStreamSubjectsRefresh(time.Hour))
	provisionStreamForRead(t, client)
	conn := client.Connection()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	resume := make(chan struct{})
	releaseWatcher := sync.OnceFunc(func() { close(resume) })
	defer releaseWatcher()
	watchers, readers := make(chan uint64, 1), make(chan uint64, 1)
	hook := func(c *Client, at streamReadStep) {
		if c != client {
			return
		}
		switch at {
		case beforeStreamAnswerWait:
			watchers <- goroutinetest.ID()
			<-resume
		case streamAnswered:
			readers <- goroutinetest.ID()
		}
	}
	previous := streamReadStepHook.Swap(&hook)
	t.Cleanup(func() { streamReadStepHook.Store(previous) })
	type result struct {
		exists bool
		err    error
	}
	answers := make(chan result, 1)
	invocations := make(chan uint64, 1)
	returned := make(chan struct{})
	var owner duty.Work
	if !owner.Go(func() {
		defer close(returned)
		invocations <- goroutinetest.ID()
		RetainRequests(ctx, func(ctx context.Context) {
			exists, err := client.StreamExists(ctx)
			answers <- result{exists, err}
		})
	}) {
		t.Fatal("the fresh invocation owner refused the scoped stream read")
	}
	t.Cleanup(func() {
		cancel()
		releaseWatcher()
		owner.Stop()
		testwait.ReceiveInCleanup(t, "the scoped invocation to return after releasing its cleanup", returned)
	})
	invocation := testwait.Receive(t, "the retained stream invocation to start", invocations)
	watcher := testwait.Receive(t, "the stream watcher to finish status-listener registration", watchers)
	reader := testwait.Receive(t, "the real StreamInfo helper to send its answer", readers)
	testwait.Eventually(t, "the actual StreamInfo helper to return before the connection lock is held", func() bool {
		return !goroutinetest.Live(reader)
	})
	testwait.Until(t, "the registered stream watcher to wait at its release barrier", func() (string, bool) {
		trace, live := goroutinetest.Trace(watcher)
		header, _, _ := strings.Cut(trace, "\n")
		return trace, live && strings.Contains(header, "[chan receive") && strings.Contains(trace, "(*Client).streamReadWatch(")
	})
	releaseLock := hold.HoldWriteLock(t, conn)
	defer releaseLock()
	if t.Failed() {
		return
	}
	cancel()
	got, answered := testwait.Within(answers, streamLossWithin)
	if !answered {
		t.Fatalf("StreamExists did not answer within %s of cancellation while the connection writer was held", streamLossWithin)
	}
	if got.exists || !errors.Is(got.err, context.Canceled) {
		t.Errorf("the canceled stream read returned (%t, %v), want (false, context.Canceled)", got.exists, got.err)
	}
	testnats.RequireLockHeld(t, conn)
	owner.Stop()
	waiter, waited := callExitClose(t, owner.Wait)
	t.Cleanup(func() {
		cancel()
		releaseWatcher()
		releaseLock()
		testwait.ReceiveInCleanup(t, "the canonical owner Wait to return after releasing the watcher and the writer", waited)
	})
	releaseWatcher()
	if _, done := testwait.Within(waited, streamLossWithin); !done {
		invocationTrace, _ := goroutinetest.Trace(invocation)
		waiterTrace, _ := goroutinetest.Trace(waiter)
		releaseLock()
		testwait.Receive(t, "the canonical owner Wait to return after releasing the held writer", waited)
		t.Fatalf("the canonical owner Wait did not return within %s of the watcher's release while the same connection writer remained held:\ninvocation:\n%s\nWait:\n%s", streamLossWithin, invocationTrace, waiterTrace)
	}
	testnats.RequireLockHeld(t, conn)
	testwait.Receive(t, "the actual retained stream invocation to return before its owner's Wait", returned)
	testwait.Eventually(t, "the actual outer stream helper to return with the writer still held", func() bool {
		return !goroutinetest.Live(watcher)
	})
	if err := owner.WaitContext(ctx); err != nil {
		t.Errorf("the scoped owner stayed busy after its stream read and listener cleanup returned: %v", err)
	}
	testnats.RequireLockHeld(t, conn)
}
