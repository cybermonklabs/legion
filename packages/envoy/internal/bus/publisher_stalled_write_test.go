package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A refusal nats.go made of a message for its size is named without waiting for nats.go's
// connection lock (Client.refused reads Client.maxPayload). The test owns that mutex until
// cleanup (HoldWriteLockUnfrozen), so no native write deadline can release it while Answers
// waits through the shared give-up. The answer must wrap ErrTooLarge and name the message's
// exact size and the server's bound while the same connection's lock remains held.
func TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t, WithConnectInBackground())...)
	conn := client.Connection()
	testwait.Until(t, "the background connection to report its payload limit", func() (bool, bool) {
		connected := client.ConnectedConn() == conn && client.maxPayload.Load() != 0
		return connected, connected
	})
	limit := conn.MaxPayload()
	payload := make([]byte, limit+1)
	// Get nats.go's own refusal before the test takes its connection lock, then format
	// that refusal under the owned hold.
	refusal := conn.Publish("testbus.too-large", payload)
	if !errors.Is(refusal, nats.ErrMaxPayload) {
		t.Fatalf("oversized publish returned %v, want ErrMaxPayload", refusal)
	}
	hold.HoldWriteLockUnfrozen(t, conn)
	got := testnats.Answers(t, "the oversized-envelope diagnostic", func() error {
		return client.refused(refusal, &nats.Msg{Subject: "testbus.too-large", Data: payload})
	})[0]
	testnats.RequireLockHeld(t, conn)
	want := fmt.Sprintf("%v: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, len(payload), limit)
	if !errors.Is(got, ErrTooLarge) || got.Error() != want {
		t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge", got, want)
	}
}

func TestAKeyValueSizeDiagnosticDoesNotWaitForAStalledWrite(t *testing.T) {
	// Not parallel: goroutinetest.Traces matches the bucket read among the process's goroutines.
	start := time.Now()
	fake := clocktest.New(start)
	client, hold := heldHandshakeClient(t, answered(t, WithClock(fake))...)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const bucket, key, valueBound = "kv_stalled_size", "large", 4096
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage, MaxValueSize: valueBound})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })

	// Get both real refusals before the test takes the connection lock. Then run only
	// the formatter, so a write's own wait for the lock cannot mask a diagnostic wait.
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
	release := hold.HoldWriteLockUnfrozen(t, conn)

	t.Run("server max payload", func(t *testing.T) {
		got := testnats.Answers(t, "the oversized-KV diagnostic", func() error {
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
		returned := make(chan struct{})
		t.Cleanup(func() {
			release()
			wait := testwait.UntilGiveUp(t)
			if t.Failed() || wait <= 0 {
				wait = testwait.CleanupShare
			}
			if _, joined := testwait.Within(returned, wait); !joined {
				t.Error("the bucket-size diagnostic did not return after the connection lock was released in cleanup")
			}
		})
		go func() {
			defer close(returned)
			formatted <- kv.tooLarge(key, valueSize, bucketRefusal)
		}()
		// Wait for the real STREAM.INFO send to reach nats.go's lock, after it checked
		// its context. Moving the clock earlier could make the send return on its own.
		testwait.Until(t, "the bucket-size read to reach the connection lock", func() (string, bool) {
			for _, trace := range goroutinetest.Traces() {
				if strings.Contains(trace, "KeyValue.tooLarge") && strings.Contains(trace, "(*Conn).useOldRequestStyle(") {
					return trace, true
				}
			}
			return "no bucket-size read at nats.go's request lock", false
		})
		end := start.Add(RequestTimeout)
		standJustBefore(t, fake, end, "the bucket-size read's RequestTimeout")
		requireNothingYet(t, formatted, "the bucket-size diagnostic")
		fake.Set(end)
		got := testnats.Answers(t, "the bucket-size diagnostic at RequestTimeout", func() error {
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

func TestAConnectedEventReportsStateWhileThePayloadReadIsHeld(t *testing.T) {
	t.Parallel()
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
	done := make(chan struct{})
	t.Cleanup(func() {
		release()
		wait := testwait.UntilGiveUp(t)
		if t.Failed() || wait <= 0 {
			wait = testwait.CleanupShare
		}
		if _, joined := testwait.Within(done, wait); !joined {
			t.Error("the payload report did not return after the connection lock was released in cleanup")
		}
	})
	go func() {
		client.noteConnection(conn, true)
		close(done)
	}()
	testwait.Until(t, "the connected flag", func() (bool, bool) {
		connected := client.Connected()
		return connected, connected
	})
	testnats.RequireLockHeld(t, conn)
	requireNothingYet(t, done, "the payload report while the connection lock is held")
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
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	conn, err := nats.Connect(hold.URL(), nats.Timeout(testwait.UntilGiveUp(t)/2), nats.ReconnectWait(10*time.Millisecond))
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
	err = hold.AnswersWithinAttempt(t, conn, "the background install to return during the held handshake", func() error {
		return client.install(conn, false, false)
	})[0]
	if err != nil {
		t.Fatalf("the background install returned %v", err)
	}
	if client.Connected() || client.maxPayload.Load() != 0 {
		t.Fatal("the background install reported a connection or payload limit before its connected event")
	}
}

func TestAStoredPublishKeepsItsBoundWhileAConnectionEventWaitsForAStalledWrite(t *testing.T) {
	t.Parallel()
	start := time.Now()
	clock := clocktest.New(start)
	client, hold := heldHandshakeClient(t, answered(t, WithPublishAcknowledgementClock(clock))...)
	conn := client.Connection()
	release := hold.HoldWriteLockUnfrozen(t, conn)

	// Run the connection callback's bookkeeping so its Stats read gets to the real transport
	// lock.
	reading := make(chan uint64, 1)
	counted := make(chan struct{})
	t.Cleanup(func() {
		release()
		wait := testwait.UntilGiveUp(t)
		if t.Failed() || wait <= 0 {
			wait = testwait.CleanupShare
		}
		if _, joined := testwait.Within(counted, wait); !joined {
			t.Error("the connection event did not return after the connection lock was released in cleanup")
		}
	})
	go func() {
		reading <- goroutinetest.ID()
		client.countConnectionEvent(conn)
		close(counted)
	}()
	id := testwait.Receive(t, "the connection event's goroutine ID", reading)
	header := fmt.Sprintf("goroutine %d [", id)
	testwait.Until(t, "the connection event to wait in Stats for the held connection lock", func() (string, bool) {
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
	returned := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		release()
		wait := testwait.UntilGiveUp(t)
		if t.Failed() || wait <= 0 {
			wait = testwait.CleanupShare
		}
		if _, joined := testwait.Within(returned, wait); !joined {
			t.Error("the stored publish did not return after cancellation and release of the connection lock in cleanup")
		}
	})
	go func() {
		defer close(returned)
		_, err := client.PublishReportingDuplicateWithin(ctx, item)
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
	err := testnats.Answers(t, "the stored publish to answer at its bound without waiting for Stats", func() error {
		return <-published
	})[0]
	if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("stored publish returned %v, want the connection wait's deadline without an ambiguous send", err)
	}
	testnats.RequireLockHeld(t, conn)
	select {
	case <-counted:
		t.Fatal("the connection event finished while the connection lock was held")
	default:
	}
	release()
	testwait.Receive(t, "the connection event to finish once the connection lock is released", counted)
}
