package reread

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func enqueueSecret(t *testing.T, w *Worker, name string) {
	t.Helper()
	payload, err := marshal(name, "peer")
	if err != nil {
		t.Fatal(err)
	}
	w.enqueue(payload)
}

func TestSecretWorkerCoalescesInFirstPendingOrder(t *testing.T) {
	entered, release := make(chan string, 1104), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	w := Register(&pglisten.Hub{}, "self", func(_ context.Context, name string) error {
		entered <- name
		if name == "active" {
			<-release
		}
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); w.run(ctx) }()
	t.Cleanup(func() { cancel(); unblock(); testwait.Receive(t, "the secret worker to stop", done) })
	enqueueSecret(t, w, "active")
	if got := testwait.Receive(t, "the first secret to start", entered); got != "active" {
		t.Fatalf("first secret = %s", got)
	}
	for _, name := range []string{"second", "third", "second", "active", "third"} {
		enqueueSecret(t, w, name)
	}
	for i := range 1100 {
		enqueueSecret(t, w, fmt.Sprintf("distinct-%d", i))
	}
	unblock()
	for _, want := range []string{"second", "third", "active"} {
		if got := testwait.Receive(t, "the next pending secret", entered); got != want {
			t.Fatalf("next = %s, want %s", got, want)
		}
	}
	for i := range 1100 {
		want := fmt.Sprintf("distinct-%d", i)
		if got := testwait.Receive(t, "every distinct queued secret", entered); got != want {
			t.Fatalf("next = %s, want %s", got, want)
		}
	}
	cancel()
	testwait.Receive(t, "the worker to finish", done)
	select {
	case extra := <-entered:
		t.Fatalf("a queued duplicate was run again: %s", extra)
	default:
	}
}

func TestSecretWorkerStopsAfterCurrentItem(t *testing.T) {
	entered, release := make(chan string, 2), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	w := Register(&pglisten.Hub{}, "self", func(_ context.Context, name string) error {
		entered <- name
		<-release // The worker must join even a refresh that ignores cancellation.
		return nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); w.run(ctx) }()
	t.Cleanup(func() { cancel(); unblock(); testwait.Receive(t, "the secret worker to stop", done) })
	enqueueSecret(t, w, "current")
	testwait.Receive(t, "the current refresh to start", entered)
	enqueueSecret(t, w, "pending")
	cancel()
	select {
	case <-done:
		t.Fatal("the worker returned before its current refresh")
	default:
	}
	unblock()
	testwait.Receive(t, "the current refresh and worker to finish", done)
	enqueueSecret(t, w, "after-stop")
	if len(w.pending) != 0 || len(w.queue) != 0 {
		t.Fatal("shutdown retained queued secret names")
	}
	select {
	case extra := <-entered:
		t.Fatalf("shutdown started queued secret %s", extra)
	default:
	}
}

func TestSecretWorkerConcurrentEnqueue(t *testing.T) {
	w := Register(&pglisten.Hub{}, "self", func(context.Context, string) error { return nil })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); w.run(ctx) }()
	var work sync.WaitGroup
	for range 16 {
		work.Go(func() {
			for i := range 1000 {
				enqueueSecret(t, w, fmt.Sprint(i%10))
			}
		})
	}
	work.Wait()
	cancel()
	testwait.Receive(t, "concurrent enqueue and shutdown to finish", done)
	if len(w.pending) != 0 || len(w.queue) != 0 {
		t.Fatal("shutdown retained concurrently queued names")
	}
}
