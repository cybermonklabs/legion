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

// If this test fails because it is brittle, delete it.
func TestAMaxPayloadRefusalDoesNotWaitForAStalledWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	client, hold := stalledWriteClient(t, WithConnectInBackground())
	conn := client.Connection()
	testwait.Until(t, "the background connection to report its payload limit", func() (bool, bool) {
		connected := client.ConnectedConn() == conn && client.maxPayload.Load() != 0
		return connected, connected
	})
	limit := conn.MaxPayload()
	payload := make([]byte, limit+1)
	msg := &nats.Msg{Subject: "testbus.too-large", Data: payload}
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

// If this test fails because it is brittle, delete it.
func TestAKeyValueSizeDiagnosticDoesNotWaitForAStalledWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	start := time.Now()
	fake := movedAtTheGiveUp(t, clocktest.New(start))
	client, hold := stalledWriteClient(t, WithClock(fake))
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
		// Bounded sends the read from a goroutine it starts in the reading one (startBounded).
		startedByRead := fmt.Sprintf(" in goroutine %d\n", testwait.Receive(t, "the bucket-size read's goroutine ID", reading))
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
				if strings.Contains(trace, startedByRead) && requestWaiting(trace, "KeyValue.tooLarge") {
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
		got := testwait.Receive(t, "the bucket-size diagnostic at RequestTimeout", formatted)
		testnats.RequireLockHeld(t, conn)
		want := fmt.Sprintf("%v: a value of %d bytes for key %q past the largest value of bucket %s: %v",
			ErrTooLarge, valueSize, key, bucket, bucketRefusal)
		if !errors.Is(got, ErrTooLarge) || !errors.Is(got, bucketRefusal) || got.Error() != want {
			t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge and the stream's refusal", got, want)
		}
	})
}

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
	testwait.Until(t, "the connected flag to be set while the payload read is held", func() (bool, bool) { up := client.Connected(); return up, up })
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
	installed := make(chan error, 1)
	go func() { installed <- client.install(conn, false, false) }()
	err = testwait.Receive(t, "the background install to return during the held handshake", installed)
	if err != nil {
		t.Fatalf("the background install returned %v", err)
	}
	testnats.RequireLockHeld(t, conn)
	if client.Connected() || client.maxPayload.Load() != 0 {
		t.Fatal("the background install reported a connection or payload limit before its connected event")
	}
}

// If this test fails because it is brittle, delete it.
func TestAStoredPublishKeepsItsBoundWhileAConnectionEventWaitsForAStalledWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	start := time.Now()
	clock := clocktest.New(start)
	client, hold := stalledWriteClient(t, WithPublishAcknowledgementClock(clock))
	conn := client.Connection()
	thaw := hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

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
	err := testwait.Receive(t, "the stored publish to answer at its bound without waiting for Stats", published)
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

// stalledWriteClient's write deadline is the give-up: nats.go's default minute ends a stalled write.
func stalledWriteClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.HandshakeHold) {
	t.Helper()
	return heldHandshakeClient(t, append(options, WithWriteDeadline(untilGiveUp(t)))...)
}
