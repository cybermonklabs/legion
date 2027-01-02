package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConcurrentColdCIReaderBindWaitHonorsCallerCancellation(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	listener := makeCIStateBucket(t, url)
	t.Cleanup(listener.StopWatch)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	records := cistore.NewClientReader(publisher)
	firstCtx, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	secondCtx, cancelSecond := context.WithCancel(t.Context())
	defer cancelSecond()
	release := hold.HoldStalledWrite(t, publisher.Connection())
	if t.Failed() {
		return
	}
	start := func(ctx context.Context) (uint64, <-chan error) {
		ids, done := make(chan uint64, 1), make(chan error, 1)
		joined := make(chan struct{})
		go func() {
			defer close(joined)
			ids <- goroutinetest.ID()
			_, _, err := records.Head(ctx, "acme", "widgets", "7", strings.Repeat("a", 40))
			done <- err
		}()
		t.Cleanup(func() {
			cancelFirst()
			cancelSecond()
			release()
			testwait.ReceiveInCleanup(t, "the CI read to join", joined)
		})
		return testwait.Receive(t, "the CI read to start", ids), done
	}
	first, firstDone := start(firstCtx)
	testwait.UntilPolling(t, 10*time.Millisecond, "the first caller to enter the cold bind", func() (string, bool) {
		trace := traceOf(goroutinetest.Traces(), first)
		return trace, strings.Contains(trace, "cistore.OpenReader")
	})
	second, secondDone := start(secondCtx)
	testwait.UntilPolling(t, 10*time.Millisecond, "the second caller to wait behind the cold bind", func() (string, bool) {
		trace := traceOf(goroutinetest.Traces(), second)
		return trace, strings.Contains(trace, "cistore.(*ClientReader).bind") && !strings.Contains(trace, "cistore.OpenReader")
	})
	cancelSecond()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled bind waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("the concurrent CI bind waiter did not end within one second of cancellation:\n%s", traceOf(goroutinetest.Traces(), second))
	}
	select {
	case err := <-firstDone:
		t.Fatalf("canceling the waiter ended the first caller's bind: %v", err)
	default:
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	cancelFirst()
	select {
	case err := <-firstDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled cold bind returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("the first CI bind did not end within one second of cancellation:\n%s", traceOf(goroutinetest.Traces(), first))
	}
	release()
	if _, found, err := records.Head(testwait.Context(t), "acme", "widgets", "7", strings.Repeat("a", 40)); err != nil || found {
		t.Fatalf("retry after cancellation = found %t, %v; want a readable empty bucket", found, err)
	}
}
