package cistore

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldReaderOpen struct {
	nats.JetStreamContext
	after func()
}

func (j heldReaderOpen) KeyValue(bucket string) (nats.KeyValue, error) {
	entry, err := j.JetStreamContext.KeyValue(bucket)
	if err == nil {
		j.after()
	}
	return entry, err
}

func TestCanceledColdBindNeverInstallsAnAbandonedReader(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	openStore(t, direct)
	hold := testnats.StartHandshakeHold(t, serverURL(t))
	client, err := bus.Connect([]string{hold.URL()}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	reader := NewClientReader(client)
	release := hold.HoldWriteLockUnfrozen(t, conn)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	joined := make(chan struct{})
	ids := make(chan uint64, 1)
	go func() {
		defer close(joined)
		ids <- goroutinetest.ID()
		_, err := reader.bind(ctx)
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		release()
		testwait.ReceiveInCleanup(t, "the cold bind to join", joined)
	})
	id := testwait.Receive(t, "the cold bind to start", ids)
	testwait.UntilPolling(t, 10*time.Millisecond, "the cold bind to wait in OpenReader", func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.Contains(trace, "cistore.OpenReader")
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled cold bind returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		trace, _ := goroutinetest.Trace(id)
		t.Fatalf("the cold bind did not end on cancellation:\n%s", trace)
	}
	testnats.RequireLockHeld(t, conn)
	release()
	testwait.Until(t, "the abandoned bucket open to return after the publisher lock is released", func() ([]uint64, bool) {
		ids := goroutinetest.Running("cistore.OpenReader.func1")
		return ids, len(ids) == 0
	})
	reader.binding <- struct{}{}
	if reader.reader != nil || reader.conn != nil {
		t.Fatal("the canceled cold bind installed a cached reader")
	}
	<-reader.binding
	if _, err := reader.bind(testwait.Context(t)); err != nil {
		t.Fatalf("bind again after cancellation: %v", err)
	}
}

func TestOpenReaderBoundsTheSecondHandleOpenOnTheCallerContext(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	openStore(t, direct)
	hold := testnats.StartHandshakeHold(t, serverURL(t))
	client, err := bus.Connect([]string{hold.URL()}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	locked := make(chan func(), 1)
	js := heldReaderOpen{JetStreamContext: client.JS(), after: func() {
		release, err := hold.TakeWriteLock(conn)
		if err != nil {
			t.Errorf("hold the publisher lock after the first handle opens: %v", err)
			return
		}
		locked <- release
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		_, err := OpenReader(ctx, conn, js)
		done <- err
	}()
	release := testwait.Receive(t, "the publisher lock after the first handle open", locked)
	t.Cleanup(func() {
		cancel()
		release()
		testwait.ReceiveInCleanup(t, "the reader open to join", joined)
	})
	testwait.Until(t, "the second handle open to wait behind the publisher lock", func() ([]uint64, bool) {
		ids := goroutinetest.Running("bus.wrapKeyValue")
		return ids, len(ids) > 0
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled second handle open returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("OpenReader did not end on cancellation with its second handle waiting on the publisher lock:\n%s", strings.Join(goroutinetest.Traces(), "\n\n"))
	}
	testnats.RequireLockHeld(t, conn)
}

func TestSettlerHeadCancellationBoundsTheLockedMaxAgeRead(t *testing.T) {
	t.Parallel()
	direct, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, direct)
	h := head{"acme", "widgets", "7", strings.Repeat("a", 40)}
	if err := record(store, h.check("build", 901, "completed", "success", "2026-12-01T09:00:00Z")); err != nil {
		t.Fatal(err)
	}
	hold := testnats.StartHandshakeHold(t, serverURL(t))
	client, err := bus.Connect([]string{hold.URL()}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	locked := make(chan func(), 1)
	var once sync.Once
	reader, err := OpenReader(t.Context(), conn, client.JS(), WithSettlerLookup(), WithReaderClock(clocktest.WithNow(clock.Real(), func() time.Time {
		once.Do(func() {
			release, err := hold.TakeWriteLock(conn)
			if err != nil {
				t.Errorf("hold the publisher lock before MaxAge: %v", err)
				return
			}
			locked <- release
		})
		return time.Now()
	})))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		_, _, err := reader.Head(ctx, h.owner, h.repo, h.number, h.sha)
		done <- err
	}()
	release := testwait.Receive(t, "the publisher lock before the MaxAge read", locked)
	t.Cleanup(func() {
		cancel()
		release()
		testwait.ReceiveInCleanup(t, "the head read to join", joined)
	})
	testwait.Until(t, "the MaxAge read to wait on the publisher's held lock", func() ([]uint64, bool) {
		ids := goroutinetest.Running("bus.KeyValue.ReadStreamState")
		return ids, len(ids) > 0
	})
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the canceled MaxAge read returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("the settler Head did not end on cancellation with MaxAge waiting on the publisher lock:\n%s", strings.Join(goroutinetest.Traces(), "\n\n"))
	}
	testnats.RequireLockHeld(t, conn)
}
