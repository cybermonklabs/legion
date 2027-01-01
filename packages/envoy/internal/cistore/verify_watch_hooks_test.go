//go:build testhooks

package cistore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

type requestWatchStop struct {
	entered chan struct{}
	release <-chan struct{}
	stopped chan struct{}
	once    sync.Once
	err     error
}

type heldRequestWatchStops struct {
	jetstream.KeyValue
	stops map[string]*requestWatchStop
}

func (k heldRequestWatchStops) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil || k.stops[keys] == nil {
		return watcher, err
	}
	return &heldRequestWatchStop{KeyWatcher: watcher, stop: k.stops[keys]}, nil
}

type heldRequestWatchStop struct {
	jetstream.KeyWatcher
	stop *requestWatchStop
}

func (w *heldRequestWatchStop) Stop() error {
	w.stop.once.Do(func() {
		close(w.stop.entered)
		if w.stop.release != nil {
			<-w.stop.release
		}
		w.stop.err = w.KeyWatcher.Stop()
		close(w.stop.stopped)
	})
	return w.stop.err
}

func TestVerifyWatchEndEndsBothWatchesWhileEitherStopStalls(t *testing.T) {
	t.Parallel()
	for _, stalled := range []string{verifyRequestKeys, readRequestKeys} {
		t.Run(stalled, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			openStore(t, conn)
			release := make(chan struct{})
			var released sync.Once
			defer released.Do(func() { close(release) })
			stops := map[string]*requestWatchStop{}
			for _, keys := range []string{verifyRequestKeys, readRequestKeys} {
				stop := &requestWatchStop{entered: make(chan struct{}), stopped: make(chan struct{})}
				if keys == stalled {
					stop.release = release
				}
				stops[keys] = stop
			}
			writer := dispatchWriter(t, conn, WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
				return bus.NewKeyValue(kv.Legacy(), heldRequestWatchStops{KeyValue: kv.WatchHandle(), stops: stops}, kv.Streams())
			}))
			if _, err := writer.VerifyRequests(testwait.Context(t)); err != nil {
				t.Fatalf("start the verify watch: %v", err)
			}
			if _, err := writer.ReadRequests(testwait.Context(t)); err != nil {
				t.Fatalf("start the read watch: %v", err)
			}

			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			ended := make(chan struct{})
			go func() {
				writer.requests.End(ctx)
				close(ended)
			}()
			select {
			case <-stops[stalled].entered:
			case <-ctx.Done():
				t.Fatalf("the stalled %s watch's stop never began within the caller's deadline: %v", stalled, ctx.Err())
			}
			for keys, stop := range stops {
				if keys == stalled {
					continue
				}
				select {
				case <-stop.stopped:
					if err := ctx.Err(); err != nil {
						t.Fatalf("the healthy %s watch closed only after the caller's deadline while %s stalled: %v", keys, stalled, err)
					}
					if stop.err != nil {
						t.Fatalf("the healthy %s watch's stop failed: %v", keys, stop.err)
					}
				case <-ctx.Done():
					t.Fatalf("the healthy %s watch did not close within the caller's deadline while %s stalled: %v", keys, stalled, ctx.Err())
				}
			}
			select {
			case <-ended:
				t.Fatal("End returned before the stalled stop completed or the caller's deadline ended")
			default:
			}
			cancel()
			testwait.Receive(t, "End to return when the caller cancels despite the stalled stop", ended)
			released.Do(func() { close(release) })
			testwait.Receive(t, "the released stop to delete its consumer", stops[stalled].stopped)
			if err := stops[stalled].err; err != nil {
				t.Fatalf("the stalled %s watch's stop failed after release: %v", stalled, err)
			}
		})
	}
}
