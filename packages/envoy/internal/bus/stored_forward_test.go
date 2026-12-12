package bus_test

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A forward counts once the stream stores it: no session subscribes to its agent subject, so
// StartRequestStoredTo's wait returns nil on the stream's acknowledgement and
// stores the forward once however often it is sent (its Nats-Msg-Id). On a subject no stream
// captures and nobody subscribes it returns ErrForwardNotStored.
func TestStartRequestStoredToCountsTheStreamsAcknowledgementAlone(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	item := contracts.Envelope{
		EventID:        "evt_stored_only",
		Source:         "agent",
		SourceEventID:  "src_stored_only",
		Topic:          "notifications.role.stored-only",
		DedupeKey:      "publish.stored-only",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a stored forward to a session's agent subject",
		TraceID:        "trace_stored_only",
	}
	// The window outlasts the test run, so a start or wait that misses its answer fails
	// at testwait.Returns rather than ending on the forward's window.
	const window = 24 * time.Hour
	subject := contracts.LegacyAgentSubject("ses_serving_port")
	var acks []bus.StoredAck
	for range 2 {
		var forward *bus.PendingForward
		var err error
		testwait.Returns(t, "the stored forward's start to return after its flush", func() {
			forward, err = client.StartRequestStoredTo(subject, item, bus.ForwardMsgID(item.DedupeKey, subject), window, bus.Keep{})
		})
		if err != nil {
			t.Fatalf("StartRequestStoredTo: %v", err)
		}
		var ack bus.StoredAck
		testwait.Returns(t, "the stored forward's wait to end on the stream's acknowledgement", func() { ack, err = forward.Wait() })
		if err != nil {
			t.Fatalf("the stored forward's wait = %v, want nil on the stream's acknowledgement", err)
		}
		acks = append(acks, ack)
	}
	// The second forward under the same Nats-Msg-Id is the stream's duplicate of the first, and its
	// acknowledgement names the first's copy, which a role send answers (roleSend.deliveredHeld).
	if acks[0].Duplicate || acks[0].Sequence == 0 || !acks[1].Duplicate || acks[1].Sequence != acks[0].Sequence {
		t.Fatalf("the two forwards' acknowledgements are %+v, want the first new at a sequence and the second a duplicate naming it", acks)
	}
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if stored := info.State.Subjects[subject]; stored != 1 {
		t.Fatalf("the stream stores %d copies of the forward sent twice, want 1", stored)
	}

	const uncaptured = "test.uncaptured.serving-port"
	var forward *bus.PendingForward
	testwait.Returns(t, "the uncaptured forward's start to return after its flush", func() {
		forward, err = client.StartRequestStoredTo(uncaptured, item, bus.ForwardMsgID(item.DedupeKey, uncaptured), window, bus.Keep{})
	})
	if err != nil {
		t.Fatalf("StartRequestStoredTo on %s: %v", uncaptured, err)
	}
	testwait.Returns(t, "the forward to the uncaptured subject to end on the server's no-responders reply", func() { _, err = forward.Wait() })
	if !errors.Is(err, bus.ErrForwardNotStored) {
		t.Fatalf("the wait of a forward no stream stores = %v, want ErrForwardNotStored", err)
	}
}

// A forward with no Nats-Msg-Id is refused before anything is sent: the stored copy is the whole
// of the delivery, and an unnamed one is stored again by every attempt, so the name is required
// rather than optional. The refusal is an ErrRefused, which the listener answers at once instead
// of retrying it for the rest of the send's window (forwardRefused).
func TestStartRequestStoredToRefusesAForwardWithoutAMsgID(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subject := contracts.LegacyAgentSubject("ses_unnamed_forward")

	forward, err := client.StartRequestStoredTo(subject, contracts.Envelope{
		EventID:        "evt_unnamed",
		Source:         "agent",
		SourceEventID:  "src_unnamed",
		Topic:          "notifications.role.unnamed",
		DedupeKey:      "publish.unnamed",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a forward with no Nats-Msg-Id",
	}, "", 2*time.Second, bus.Keep{})
	if forward != nil {
		t.Fatalf("an unnamed forward returned a pending forward; want none, since nothing was sent")
	}
	if !errors.Is(err, bus.ErrNoForwardMsgID) || !errors.Is(err, bus.ErrRefused) {
		t.Fatalf("an unnamed forward returned %v, want ErrNoForwardMsgID and ErrRefused", err)
	}
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if stored := info.State.Subjects[subject]; stored != 0 {
		t.Fatalf("the stream stores %d messages on %s after a refused forward, want none", stored, subject)
	}
}

// A window's Request is the outbox's forward of one envelope to one holder, so it is named by the
// same rule and refused the same way: an unnamed request would be stored again by every attempt
// of the outbox's retry, which is what the Nats-Msg-Id exists to stop. The refusal reaches the
// caller in the request's own channel, before anything is sent.
func TestAWindowRequestRefusesAForwardWithoutAMsgID(t *testing.T) {
	t.Parallel()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subject := contracts.LegacyAgentSubject("ses_unnamed_request")

	item := contracts.Envelope{
		EventID:        "evt_unnamed_request",
		Source:         "agent",
		SourceEventID:  "src_unnamed_request",
		Topic:          "notifications.role.unnamed-request",
		DedupeKey:      "publish.unnamed-request",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a request with no Nats-Msg-Id",
	}
	answered := client.WindowUntil(nil).Request(subject, item, bus.RequestOptions{Timeout: 2 * time.Second})
	if err := testwait.Receive(t, "the unnamed request to be answered", answered); !errors.Is(err, bus.ErrNoForwardMsgID) || !errors.Is(err, bus.ErrRefused) {
		t.Fatalf("an unnamed request answered %v, want ErrNoForwardMsgID and ErrRefused", err)
	}
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if stored := info.State.Subjects[subject]; stored != 0 {
		t.Fatalf("the stream holds %d copies on %s after a refused request, want 0", stored, subject)
	}
}

// A forward's flush receives only the time left in its window, not nats.go's default 10 s.
// The recorded-bound case runs the real-clock path against a live server and records the budget
// passed to the flush, which returns nats.ErrTimeout. The frozen-server case keeps the real flush:
// a healthy-server control stores the forward, then traffic freezes on the connected socket and
// the flush times out. Both cases return the flush's timeout, not a window ended before publish.
func TestStartRequestStoredToIsBoundedByItsWindowWhenTheFlushTimesOut(t *testing.T) {
	t.Parallel()
	const window = 500 * time.Millisecond
	subject := contracts.LegacyAgentSubject("ses_stalled")
	item := contracts.Envelope{
		EventID:        "evt_stalled",
		Source:         "agent",
		SourceEventID:  "src_stalled",
		Topic:          "notifications.role.stalled-server",
		DedupeKey:      "publish.stalled",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "the server's traffic is frozen under a live connection",
		TraceID:        "trace_stalled",
	}

	t.Run("recorded-bound", func(t *testing.T) {
		var requested time.Duration
		client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.Answered(t,
			bus.WithFlushTimeout(func(_ *natsgo.Conn, timeout time.Duration) error {
				requested = timeout
				return natsgo.ErrTimeout
			}))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer client.Close()

		_, err = client.StartRequestStoredTo(subject, item, bus.ForwardMsgID(item.DedupeKey, subject), window, bus.Keep{})
		if requested <= 0 || requested > window {
			t.Fatalf("recorded flush budget = %s, want > 0 and <= the %s window", requested, window)
		}
		if !errors.Is(err, natsgo.ErrTimeout) {
			t.Fatalf("StartRequestStoredTo error = %v, want a wrapped nats.ErrTimeout from the flush", err)
		}
		if errors.Is(err, bus.ErrWindowEndedBeforePublish) {
			t.Fatalf("StartRequestStoredTo error = %v, which is ErrWindowEndedBeforePublish, but the publish was made and only its flush timed out", err)
		}
	})

	t.Run("frozen-server", func(t *testing.T) {
		srv, uri := startNATS(t)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer client.Close()

		// Control: the same subject and envelope are stored while the server runs.
		var forward *bus.PendingForward
		testwait.Returns(t, "the control forward's start to return after its flush against a healthy server", func() {
			forward, err = client.StartRequestStoredTo(subject, item, bus.ForwardMsgID(item.DedupeKey, subject), 24*time.Hour, bus.Keep{})
		})
		if err != nil {
			t.Fatalf("StartRequestStoredTo against a healthy server: %v", err)
		}
		testwait.Returns(t, "the control forward's wait to end on the stream's acknowledgement", func() { _, err = forward.Wait() })
		if err != nil {
			t.Fatalf("the stored forward's wait against a healthy server = %v, want nil", err)
		}

		// The server's traffic stops in both directions while its connection stays up.
		thaw := srv.Freeze(t)
		// Cleanups run last-in first-out, so this thaw precedes startNATS's shutdown.
		t.Cleanup(thaw)

		_, err = client.StartRequestStoredTo(subject, item, bus.ForwardMsgID(item.DedupeKey, subject), window, bus.Keep{})
		if err == nil {
			t.Fatal("StartRequestStoredTo against a frozen server returned no error; the forward cannot have been flushed")
		}
		if !errors.Is(err, natsgo.ErrTimeout) {
			t.Fatalf("StartRequestStoredTo error = %v, want a wrapped nats.ErrTimeout from the flush", err)
		}
		// The publish was made and buffered; only its flush ran out of the window, so the error is not
		// the one for a window that ended before the publish (bus.ErrWindowEndedBeforePublish), which the
		// listener marks as a forward that never left this process.
		if errors.Is(err, bus.ErrWindowEndedBeforePublish) {
			t.Fatalf("StartRequestStoredTo error = %v, which is ErrWindowEndedBeforePublish, but the publish was made and only its flush timed out", err)
		}
	})
}
