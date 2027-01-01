package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyWatcherStopStaysOnItsConnectionsTransportOwner(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "kv_retained_watcher_stop"
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	watcher, err := kv.WatchKeys(t.Context(), ">")
	if err != nil {
		t.Fatal(err)
	}
	unlock := hold.HoldWriteLock(t, conn)
	t.Cleanup(unlock)
	launch := make(chan struct{})
	launchStop := sync.OnceFunc(func() { close(launch) })
	t.Cleanup(launchStop)
	stopped := make(chan error, 1)
	if !GoOnConnection(context.Background(), watcher.Conn(), func(retained context.Context) {
		<-launch
		stopped <- watcher.StopWithin(retained)
	}) {
		t.Fatal("the watcher's connection refused the stop's retained owner before capture")
	}
	closeIt, release, joinTransport := client.CaptureClose()
	joiner, joined := callExitClose(t, joinTransport)
	t.Cleanup(func() {
		launchStop()
		unlock()
		release()
		closeIt()
		testwait.ReceiveInCleanup(t, "the watcher stop's transport join", joined)
	})
	awaitExitCloseFrame(t, joiner, ".(*transportTails).join(", joined)
	launchStop()
	leaf := testwait.Until(t, "the lower watcher stop, launched after the capture by the retained owner, to wait for the held connection lock", func() (uint64, bool) {
		select {
		case err := <-stopped:
			t.Fatalf("the watcher stop launched after the capture answered %v while the connection lock was held; want its lower stop admitted as a descendant and waiting for the lock", err)
		default:
		}
		for _, id := range goroutinetest.Running(".startBounded[") {
			trace, live := goroutinetest.Trace(id)
			header, _, _ := strings.Cut(trace, "\n")
			locked := strings.Contains(header, "[sync.RWMutex.RLock") || strings.Contains(header, "[sync.RWMutex.Lock") || strings.Contains(header, "[sync.Mutex.Lock")
			if live && locked && createdUnder(id, ".TestAKeyWatcherStopStaysOnItsConnectionsTransportOwner.func") {
				return id, true
			}
		}
		return 0, false
	})
	select {
	case <-joined:
		t.Fatal("the transport join returned while the descendant's lower stop still waited for the connection lock")
	default:
	}
	unlock()
	if err := testwait.Receive(t, "the retained watcher stop to answer after the lock's release", stopped); err != nil {
		t.Fatalf("the watcher stop launched after the capture answered %v, want nil", err)
	}
	testwait.Receive(t, "the transport join after the watcher stop's actual return", joined)
	testwait.Eventually(t, "the actual lower watcher stop to return after the transport join", func() bool {
		return !goroutinetest.Live(leaf)
	})
}

func TestAKeyWatcherStopThatTheCaptureRefusedAnswersAtOnce(t *testing.T) {
	t.Parallel()
	client, _ := heldHandshakeClient(t)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "kv_refused_watcher_stop"
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	watcher, err := kv.WatchKeys(t.Context(), ">")
	if err != nil {
		t.Fatal(err)
	}
	closeIt, release, joinTransport := client.CaptureClose()
	t.Cleanup(func() {
		release()
		closeIt()
		joinTransport()
	})
	stopped := make(chan error, 1)
	go func() { stopped <- watcher.Stop() }()
	if err := testwait.Receive(t, "a watcher stop that no retained owner launched to answer after the capture", stopped); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a watcher stop that no retained owner launched answered %v after the capture, want %v", err, nats.ErrConnectionClosed)
	}
}

type heldGetLegacy struct {
	nats.KeyValue
	key     string
	entered chan uint64
	release chan struct{}
}

func (h *heldGetLegacy) Get(key string) (nats.KeyValueEntry, error) {
	if key == h.key {
		h.entered <- goroutinetest.ID()
		<-h.release
	}
	return h.KeyValue.Get(key)
}

func TestAWatchedCallsInnerCallStaysOnItsConnectionsTransportOwnerPastTheCapturesClose(t *testing.T) {
	t.Parallel()
	client, _ := heldHandshakeClient(t)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "kv_watched_inner_call"
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	held := &heldGetLegacy{KeyValue: kv.Legacy(), key: "held", entered: make(chan uint64, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(held.release) })
	t.Cleanup(release)
	handle := NewKeyValue(held, kv.WatchHandle(), kv.Streams())
	callers, answered := make(chan uint64, 1), make(chan error, 1)
	go func() {
		callers <- goroutinetest.ID()
		_, err := handle.Get("held")
		answered <- err
	}()
	caller := testwait.Receive(t, "the held Get's goroutine to start", callers)
	leaf := testwait.Receive(t, "the Get's inner call to be held", held.entered)
	creator, leafHeader := fmt.Sprintf(" in goroutine %d\n", caller), fmt.Sprintf("goroutine %d ", leaf)
	testwait.Until(t, "the held Get's wait to follow its connection's life", func() (int, bool) {
		following := 0
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, creator) && strings.Contains(trace, "connWatch.bound") {
				following++
			}
		}
		return following, following == 1
	})
	closeIt, _, joinTransport := client.CaptureClose()
	late := make(chan error, 1)
	go func() {
		_, err := handle.Get("late")
		late <- err
	}()
	if err := testwait.Receive(t, "a watched call started after the capture to answer", late); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a watched call started after the capture with no reservation of its connection answered %v, want %v", err, nats.ErrConnectionClosed)
	}
	closeIt()
	if !conn.IsClosed() {
		t.Fatal("the capture's close returned with the client's connection still open")
	}
	if err := testwait.Receive(t, "the held Get to answer once its connection closed", answered); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the held Get answered %v once its connection closed, want %v", err, nats.ErrConnectionClosed)
	}
	testwait.Until(t, "every goroutine the Get started, except its held inner call, to leave", func() ([]string, bool) {
		var left []string
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, creator) && !strings.HasPrefix(trace, leafHeader) {
				left = append(left, trace)
			}
		}
		return left, !goroutinetest.Live(caller) && len(left) == 0
	})
	ids, joined := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(joined)
		ids <- goroutinetest.ID()
		joinTransport()
	}()
	t.Cleanup(func() {
		release()
		testwait.ReceiveInCleanup(t, "the transport join at cleanup", joined)
	})
	joiner := testwait.Receive(t, "the transport join's goroutine to start", ids)
	testwait.Until(t, "the connection's transport join to wait for the Get's held inner call", func() (string, bool) {
		select {
		case <-joined:
			t.Fatal("the connection's transport join returned while the Get's inner call was still held")
		default:
		}
		trace, live := goroutinetest.Trace(joiner)
		header, _, _ := strings.Cut(trace, "\n")
		parked := live && !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, parked && strings.Contains(trace, ".(*transportTails).join(")
	})
	release()
	testwait.Eventually(t, "the Get's inner call to return after its release", func() bool { return !goroutinetest.Live(leaf) })
	testwait.Receive(t, "the connection's transport join to return once the Get's inner call returned", joined)
}
