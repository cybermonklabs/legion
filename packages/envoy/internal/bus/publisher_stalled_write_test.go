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
	// Get nats.go's own refusal before the write holds its lock, then format that refusal
	// under the hold. The negative control reads c.Connection().MaxPayload() in refused again.
	refusal := conn.Publish("testbus.too-large", payload)
	if !errors.Is(refusal, nats.ErrMaxPayload) {
		t.Fatalf("oversized publish returned %v, want ErrMaxPayload", refusal)
	}
	hold.HoldStalledWrite(t, conn)
	got := testnats.AnswersWithin(t, time.Second, "the oversized-envelope diagnostic", func() error {
		return client.refused(refusal, len(payload))
	})[0]
	testnats.RequireLockHeld(t, conn)
	want := fmt.Sprintf("%v: an envelope of %d bytes against the server's max payload of %d bytes", ErrTooLarge, len(payload), limit)
	if !errors.Is(got, ErrTooLarge) || got.Error() != want {
		t.Fatalf("diagnostic returned %v, want %q wrapping ErrTooLarge", got, want)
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
	// lock. The negative control moves that read back under Client.mu in countConnectionEvent.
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
