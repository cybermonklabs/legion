package bus

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite(t *testing.T) {
	// Not parallel: the oversized-envelope diagnostic must return within 1 s on the wall clock.
	testnats.RequireSocketQueues(t)
	client, hold := heldHandshakeClient(t, WithConnectInBackground())
	conn := client.Connection()
	testwait.Until(t, "the background connection to report its payload limit", func() (bool, bool) {
		connected := client.ConnectedConn() == conn && client.maxPayload.Load() != 0
		return connected, connected
	})
	limit := conn.MaxPayload()
	payload := make([]byte, limit+1)
	msg := &nats.Msg{Subject: "testbus.too-large", Data: payload}
	// Get nats.go's own refusal before the write holds its lock, then format that refusal
	// under the hold.
	refusal := conn.PublishMsg(msg)
	if !errors.Is(refusal, nats.ErrMaxPayload) {
		t.Fatalf("oversized publish returned %v, want ErrMaxPayload", refusal)
	}
	hold.HoldStalledWrite(t, conn)
	got := testnats.AnswersWithin(t, time.Second, "the oversized-envelope diagnostic", func() error {
		return client.refused(refusal, msg)
	})[0]
	testnats.RequireLockHeld(t, conn)
	want := fmt.Sprintf("%v: an envelope of %d bytes against the server's max payload of %d bytes", ErrTooLarge, len(payload), limit)
	if !errors.Is(got, ErrTooLarge) || got.Error() != want {
		t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge", got, want)
	}
}

func TestAKeyValueSizeDiagnosticDoesNotWaitForAStalledWrite(t *testing.T) {
	// Not parallel: each size diagnostic must answer within 1 s on the wall clock when its wait is over.
	testnats.RequireSocketQueues(t)
	start := time.Now()
	fake := clocktest.New(start)
	readClock := &bucketSizeReadClock{Fake: fake, entered: make(chan context.Context, 1)}
	client, hold := heldHandshakeClient(t, WithClock(readClock))
	conn := client.Connection()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket, key, valueBound = "kv_stalled_size", "large", 4096
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, MaxValueSize: valueBound})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	// Get both real refusals before an independent write takes the lock. Then run only
	// the formatter, so the write's own wait for the lock cannot mask a diagnostic wait.
	limit := conn.MaxPayload()
	payloadSize := int(limit) + 1
	_, payloadRefusal := kv.Legacy().Put(key, make([]byte, payloadSize))
	if !errors.Is(payloadRefusal, nats.ErrMaxPayload) {
		t.Fatalf("oversized KV write returned %v, want ErrMaxPayload", payloadRefusal)
	}
	const valueSize = valueBound + 1
	_, bucketRefusal := kv.Legacy().Put(key, make([]byte, valueSize))
	var apiErr *nats.APIError
	if !errors.As(bucketRefusal, &apiErr) || apiErr.ErrorCode != jsStreamMessageExceedsMaximum {
		t.Fatalf("KV write past the bucket limit returned %v, want the stream's size refusal", bucketRefusal)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	t.Run("server max payload", func(t *testing.T) {
		got := testnats.AnswersWithin(t, time.Second, "the oversized-KV diagnostic", func() error {
			return kv.tooLarge(key, payloadSize, payloadRefusal)
		})[0]
		testnats.RequireLockHeld(t, conn)
		want := fmt.Sprintf("%v: a value of %d bytes for key %q against the server's max payload of %d bytes: %v",
			ErrTooLarge, payloadSize, key, limit, payloadRefusal)
		if !errors.Is(got, ErrTooLarge) || !errors.Is(got, nats.ErrMaxPayload) || got.Error() != want {
			t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge and ErrMaxPayload", got, want)
		}
	})

	t.Run("bucket max value", func(t *testing.T) {
		formatted := make(chan error, 1)
		go func() {
			readClock.caller.Store(goroutinetest.ID())
			formatted <- kv.tooLarge(key, valueSize, bucketRefusal)
		}()
		// A stack snapshot alone cannot order the live request's precheck before the clock move.
		live := testwait.Receive(t, "the bucket-size read's live context to reach the native request lock", readClock.entered)
		if err := live.Err(); err != nil {
			t.Fatalf("the bucket-size read reached the native request lock with an ended context: %v", err)
		}
		testnats.RequireLockHeld(t, conn)
		end := start.Add(RequestTimeout)
		standJustBefore(t, fake, end, "the bucket-size read's RequestTimeout")
		requireNothingYet(t, formatted, "the bucket-size diagnostic")
		fake.Set(end)
		got := testnats.AnswersWithin(t, time.Second, "the bucket-size diagnostic at RequestTimeout", func() error {
			return <-formatted
		})[0]
		testnats.RequireLockHeld(t, conn)
		want := fmt.Sprintf("%v: a value of %d bytes for key %q past the largest value of bucket %s: %v",
			ErrTooLarge, valueSize, key, bucket, bucketRefusal)
		if !errors.Is(got, ErrTooLarge) || !errors.Is(got, bucketRefusal) || got.Error() != want {
			t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge and the stream's refusal", got, want)
		}
	})
}

type bucketSizeReadClock struct {
	*clocktest.Fake
	caller  atomic.Uint64
	entered chan context.Context
}

func (c *bucketSizeReadClock) WithTimeout(parent context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := c.Fake.WithTimeout(parent, wait)
	// Setup and background requests must not satisfy the diagnostic's readiness observation.
	if caller := c.caller.Load(); caller != 0 && caller == goroutinetest.ID() {
		ctx = &bucketSizeReadContext{Context: ctx, entered: c.entered}
	}
	return ctx, cancel
}

type bucketSizeReadContext struct {
	context.Context
	checked atomic.Bool
	once    sync.Once
	entered chan context.Context
}

func (c *bucketSizeReadContext) Done() <-chan struct{} {
	done := c.Context.Done()
	// In lockRequest, Done after a live Err check is the wait after a failed native TryLock.
	if c.checked.Load() && c.Context.Err() == nil && bucketSizeReadAtRequestLock() {
		c.once.Do(func() { c.entered <- c.Context })
	}
	return done
}

func (c *bucketSizeReadContext) Err() error {
	err := c.Context.Err()
	if err == nil && bucketSizeReadAtRequestLock() {
		c.checked.Store(true)
	}
	return err
}

func bucketSizeReadAtRequestLock() bool {
	var callers [16]uintptr
	n := runtime.Callers(2, callers[:])
	frames := runtime.CallersFrames(callers[:n])
	for {
		frame, more := frames.Next()
		if strings.HasPrefix(frame.Function, "github.com/nats-io/nats") && strings.HasSuffix(frame.Function, ".(*Conn).lockRequest") {
			return true
		}
		if !more {
			return false
		}
	}
}

func TestAConnectedEventReportsStateWhileThePayloadReadIsHeld(t *testing.T) {
	// Not parallel: the connected flag must be set within 1 s on the wall clock while the payload read is held.
	// Dial without the bus callbacks, so only the event below can set the flag.
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	conn := testnats.Connect(t, hold.URL())
	t.Cleanup(conn.Close)
	client := &Client{name: t.Name()}
	t.Cleanup(func() { forgetClient(client) })
	if err := client.install(conn, false, false); err != nil {
		t.Fatal(err)
	}
	release := hold.HoldWriteLockUnfrozen(t, conn)
	defer release()
	done := make(chan struct{})
	go func() {
		client.noteConnection(conn, true)
		close(done)
	}()
	testnats.AnswersWithin(t, time.Second, "publish the connected state without reading the payload limit", func() error {
		testwait.Eventually(t, "the connected flag", client.Connected)
		return nil
	})
	testnats.RequireLockHeld(t, conn)
	release()
	testwait.Receive(t, "the payload report to finish after the connection lock is released", done)
}

func TestTheMaxPayloadDiagnosticFollowsTheInstalledConnection(t *testing.T) {
	t.Parallel()
	_, oldURL := testnats.Start(t)
	_, newURL := testnats.StartConfig(t, "max_payload: 2097152", []string{"-js"}, true)
	old, replacement := testnats.Connect(t, oldURL), testnats.Connect(t, newURL)
	t.Cleanup(old.Close)
	t.Cleanup(replacement.Close)
	oldLimit, newLimit := old.MaxPayload(), replacement.MaxPayload()
	if oldLimit == newLimit {
		t.Fatalf("the servers advertised the same payload limit, %d", oldLimit)
	}
	client := &Client{name: t.Name()}
	t.Cleanup(func() { forgetClient(client) })
	if err := client.install(old, false, true); err != nil {
		t.Fatalf("install the first connection: %v", err)
	}
	client.noteConnection(replacement, true)
	if got := client.maxPayload.Load(); got != oldLimit {
		t.Fatalf("an early connect of the replacement set the limit to %d, want %d", got, oldLimit)
	}
	// A background install must take the early report without reading the transport itself.
	if err := client.install(replacement, false, false); err != nil {
		t.Fatalf("install the replacement: %v", err)
	}
	if got := client.maxPayload.Load(); got != newLimit {
		t.Fatalf("the replacement set the limit to %d, want %d", got, newLimit)
	}
	client.noteConnection(old, true)
	if got := client.maxPayload.Load(); got != newLimit {
		t.Fatalf("a late event of the old connection set the limit to %d, want %d", got, newLimit)
	}
}

func TestABackgroundInstallDoesNotWaitForAHeldHandshake(t *testing.T) {
	// Not parallel: the background install must return within 1 s on the wall clock during the held handshake.
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	conn, err := nats.Connect(hold.URL(), nats.ReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the handshake hold: %v", err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(hold.Release)
	hold.HoldReconnectUntilEnded(t, conn)

	client := &Client{name: t.Name()}
	t.Cleanup(func() { forgetClient(client) })
	// The constructor has a connection but no report yet. A synchronous MaxPayload read in
	// the background install would wait for the handshake's lock.
	err = testnats.AnswersWithin(t, time.Second, "the background install to return during the held handshake", func() error {
		return client.install(conn, false, false)
	})[0]
	if err != nil {
		t.Fatalf("the background install returned %v", err)
	}
	testnats.RequireLockHeld(t, conn)
	if client.Connected() || client.maxPayload.Load() != 0 {
		t.Fatal("the background install reported a connection or payload limit before its connected event")
	}
}

func TestAStoredPublishKeepsItsBoundWhileAConnectionEventWaitsForAStalledWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	start := time.Now()
	clock := clocktest.New(start)
	client, hold := heldHandshakeClient(t, WithPublishAcknowledgementClock(clock))
	conn := client.Connection()
	thaw := hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	// Run the connection callback's bookkeeping so its Stats read gets to the real transport
	// lock.
	reading := make(chan uint64, 1)
	counted := make(chan struct{})
	go func() {
		reading <- goroutinetest.ID()
		client.countConnectionEvent(conn)
		close(counted)
	}()
	id := testwait.Receive(t, "the connection event's goroutine ID", reading)
	header := fmt.Sprintf("goroutine %d [", id)
	testwait.Until(t, "the connection event to wait in Stats for the stalled write", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) {
				return trace, strings.Contains(trace, "(*Conn).Stats(")
			}
		}
		return "no trace for the connection event", false
	})

	// Dispatch's queue for an unknown session sends this kind of envelope through the stored
	// path. The connection read must not inherit the callback's unbounded wait for Stats.
	item := contracts.AgentSendEnvelope("ses_stalled", "msg-1:send", contracts.Message{Text: "queue this"})
	published := make(chan error, 1)
	go func() {
		_, err := client.PublishReportingDuplicateWithin(context.Background(), item)
		published <- err
	}()
	end := start.Add(publishBound)
	clock.AwaitArmedAt(t, "the stored publish's bound", end)
	clock.Set(end.Add(-time.Nanosecond))
	select {
	case err := <-published:
		t.Fatalf("stored publish answered %v before its bound", err)
	default:
	}
	clock.Set(end)
	err := testnats.AnswersWithin(t, time.Second, "the stored publish to answer at its bound without waiting for Stats", func() error {
		return <-published
	})[0]
	if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("stored publish returned %v, want the connection wait's deadline without an ambiguous send", err)
	}
	testnats.RequireLockHeld(t, conn)
	select {
	case <-counted:
		t.Fatal("the connection event finished while the write was held")
	default:
	}
	thaw()
	testwait.Receive(t, "the connection event to finish once the write is released", counted)
}
