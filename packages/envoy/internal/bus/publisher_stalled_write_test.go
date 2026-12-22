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

func TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	// A stalled write holds nats.go's lock until the client's write deadline, a minute unless the
	// row sets one: the time left to its give-up.
	client, hold := heldHandshakeClient(t, WithConnectInBackground(), WithWriteDeadline(untilGiveUp(t)))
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
	got := testnats.Answers(t, "the oversized-envelope diagnostic", func() error {
		return client.refused(refusal, msg)
	})[0]
	testnats.RequireLockHeld(t, conn)
	want := fmt.Sprintf("%v: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, len(payload), limit)
	if !errors.Is(got, ErrTooLarge) || got.Error() != want {
		t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge", got, want)
	}
}

func TestAKeyValueSizeDiagnosticDoesNotWaitForAStalledWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	start := time.Now()
	fake := movedAtTheGiveUp(t, clocktest.New(start))
	// A stalled write holds nats.go's lock until the client's write deadline, a minute unless the
	// row sets one: the time left to its give-up.
	client, hold := heldHandshakeClient(t, WithClock(fake), WithWriteDeadline(untilGiveUp(t)))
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
		reading := make(chan uint64, 1)
		go func() {
			reading <- goroutinetest.ID()
			formatted <- kv.tooLarge(key, valueSize, bucketRefusal)
		}()
		// The read's own goroutine, since a test running beside this one can make a KeyValue.tooLarge
		// read of its own.
		header := fmt.Sprintf("goroutine %d [", testwait.Receive(t, "the bucket-size read's goroutine ID", reading))
		// Wait for the real STREAM.INFO send to wait in nats.go's request, after it checked its
		// context (requestWaiting). Moving the clock earlier could make the send return on its own.
		var early error
		answeredEarly := false
		testwait.Until(t, "the bucket-size read to wait in nats.go's request, past its context check", func() (string, bool) {
			select {
			case early = <-formatted:
				answeredEarly = true
				return "", true
			default:
			}
			for _, trace := range goroutinetest.Traces() {
				if strings.HasPrefix(trace, header) && requestWaiting(trace, "KeyValue.tooLarge") {
					return trace, true
				}
			}
			return "no bucket-size read waiting in nats.go's request", false
		})
		if answeredEarly {
			t.Fatalf("the bucket-size diagnostic answered %v before its read was seen waiting in nats.go's request: the frozen write let the read through", early)
		}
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

// requestWaiting reports whether trace, one goroutine's stack (goroutinetest.Traces), is a request
// that caller made, parked in nats.go's request after its check of the request's context
// (nats.go@v1.55.0 context.go:49). Past that check the request waits in one of three places, each
// inside requestWithContext: the read lock of the request style (useOldRequestStyle, :57), the
// connection lock its send takes (createNewRequestAndSend, :60), and its reply or its context's
// end (:67). From none of them can the read return while a frozen write holds the lock: at the
// first two it waits on that lock, which no context ends, and at the third, once its context ends,
// it takes the same lock to delete its entry in respMap (:75-78). The row's earlier wait matched the
// first alone. A read that waits at either of the others, as one does once the lock has been let go
// between the write the row froze and the next, was never matched, and that wait polled until the
// test binary's deadline. A goroutine that runs is at none of them.
func requestWaiting(trace, caller string) bool {
	header, _, _ := strings.Cut(trace, "\n")
	if strings.Contains(header, "[running") || strings.Contains(header, "[runnable") {
		return false
	}
	return strings.Contains(trace, caller) && strings.Contains(trace, "(*Conn).requestWithContext(")
}

func TestAConnectedEventReportsStateWhileThePayloadReadIsHeld(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	// Dial without the bus callbacks, so only the event below can set the flag.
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
	testwait.Until(t, "the connected flag", func() (bool, bool) { up := client.Connected(); return up, up })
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
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, unauthenticatedServer(t))
	conn, err := nats.Connect(hold.URL(), nats.ReconnectWait(10*time.Millisecond), nats.Timeout(untilGiveUp(t)))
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
	testnats.RequireSocketQueues(t)
	start := time.Now()
	clock := clocktest.New(start)
	// A stalled write holds nats.go's lock until the client's write deadline, a minute unless the
	// row sets one: the time left to its give-up.
	client, hold := heldHandshakeClient(t, WithPublishAcknowledgementClock(clock), WithWriteDeadline(untilGiveUp(t)))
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
	err := testnats.Answers(t, "the stored publish to answer at its bound without waiting for Stats", func() error {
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
