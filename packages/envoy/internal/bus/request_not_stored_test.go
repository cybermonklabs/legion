package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A role forward is a window's Request to the holder's agent subject, under the forward's
// ForwardMsgID, which only the stream answers. On a three-copy stream with a byte limit
// (in-process three-server cluster), a full stream refuses such a forward with an error
// acknowledgement, which settles the forward as ErrStreamFull the moment it comes back and leaves
// the stream holding nothing of it. Once the stream has room, the forward sent again under the
// same id is stored on the holder's subject, exactly once: a further send under that id leaves
// that one copy and adds no second. A window whose deadline has passed writes nothing at all: its
// forward answers ErrWindowDeadline before anything is sent, and the stream holds nothing of it
// once it has stored a marker the same connection sent after it.
func TestAForwardRequestTheFullClusterStreamRefusedIsStoredOnceTheStreamHasRoom(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	cluster := testnats.StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	client := startOnCluster(t, cluster, answered(t, WithReplicas(3), WithStreamMaxBytes(limit),
		WithWindowClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	// The row's own reads and purges of the stream need answers, so its JetStream context waits to
	// the test's give-up (testnats.MaxWait), not Cluster.JetStream's ten seconds, which a loaded
	// runner can pass. nats.go's PurgeStream takes no wait of its own call, so the context's is the
	// one it keeps.
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.AwaitSettledStream(t, js, Stream)

	// forward is the envelope the outbox sends a role's holder, its topic the role's whatever
	// subject it goes to.
	forward := func(name string) contracts.Envelope {
		return contracts.Envelope{
			EventID:       "evt-" + name,
			Source:        "dispatch",
			SourceEventID: "src-" + name,
			Topic:         contracts.RoleTopicPrefix + "request-not-stored",
			DedupeKey:     "envoy.role.forward.dispatch-" + name,
			IssuedAt:      contracts.NowMillis(),
		}
	}
	// held is how many messages the stream holds on subject.
	held := func(subject string) uint64 {
		t.Helper()
		info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		return info.State.Subjects[subject]
	}
	// answer waits for outcome's answer. Each request here carries the binary's own bound as its
	// timeout (testwait.Remaining), a hang guard and not a span of this test's, so a loaded machine
	// that is slow to store a forward on the three-copy stream fails no request.
	answer := func(outcome <-chan error) error {
		t.Helper()
		return testwait.Receive(t, "the request to be answered", outcome)
	}
	// refused fills the stream until it holds too much to store even a one-byte message
	// (testnats.FillStream), forwards item to holder under opts, which the full stream refuses
	// with an error acknowledgement that settles the forward as ErrStreamFull at once, and purges
	// the stream, leaving it with room to store the forward.
	refused := func(round int, holder string, item contracts.Envelope, opts RequestOptions) {
		t.Helper()
		testnats.FillStream(t, client.JS(), Stream, "notifications.github.fill")
		err := answer(client.WindowUntil(nil).Request(holder, item, opts))
		if !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrNotAcknowledged) {
			t.Fatalf("round %d: a forward into the full stream = %v, want ErrStreamFull and no ErrNotAcknowledged", round, err)
		}
		if n := held(holder); n != 0 {
			t.Fatalf("round %d: the full stream holds %d copies on %s, want none", round, n, holder)
		}
		if err := js.PurgeStream(Stream); err != nil {
			t.Fatalf("round %d: purge the stream: %v", round, err)
		}
	}

	holder := contracts.LegacyAgentSubject("ses_forward_stored")
	item := forward("stored")
	opts := RequestOptions{MsgID: ForwardMsgID(item.DedupeKey, holder), Timeout: testwait.Remaining(t, 30*time.Second)}
	refused(1, holder, item, opts)
	if err := answer(client.WindowUntil(nil).Request(holder, item, opts)); err != nil {
		t.Fatalf("the forward retried once the stream had room = %v, want nil", err)
	}
	if n := held(holder); n != 1 {
		t.Fatalf("the retried forward answered nil and the stream holds %d copies on %s, want 1", n, holder)
	}

	// The same forward sent again is stored once: the stream answers under the id from the copy it
	// already holds and stores no second one.
	if err := answer(client.WindowUntil(nil).Request(holder, item, opts)); err != nil {
		t.Fatalf("the forward sent again once the stream held it = %v, want nil", err)
	}
	if n := held(holder); n != 1 {
		t.Fatalf("the forward sent again left %d copies on %s, want 1", n, holder)
	}

	fencedHolder := contracts.LegacyAgentSubject("ses_forward_fenced")
	fenced := forward("fenced")
	// The window's deadline is a moment long past, which reads no clock: the window's clock reads a
	// later Now (expired), so the window has expired before its first send.
	fencedOpts := RequestOptions{MsgID: ForwardMsgID(fenced.DedupeKey, fencedHolder), Timeout: testwait.Remaining(t, 30*time.Second)}
	fencedWindow := client.WindowUntil(func() time.Time { return time.Unix(1, 0) })
	if err := answer(fencedWindow.Request(fencedHolder, fenced, fencedOpts)); !errors.Is(err, ErrWindowDeadline) {
		t.Fatalf("a forward through a window whose deadline has passed = %v, want ErrWindowDeadline", err)
	}
	// The stream stores what the client's connection sends in the order it sends it, so once it has
	// stored a marker sent after the fenced forward on that connection, it holds whatever of the
	// forward went out before the marker, however late it stored it. The marker's wait is the
	// binary's own bound, not a span of this test's.
	markerHolder := contracts.LegacyAgentSubject("ses_forward_fence_marker")
	marker := forward("fence-marker")
	markerOpts := RequestOptions{MsgID: ForwardMsgID(marker.DedupeKey, markerHolder), Timeout: testwait.Remaining(t, 30*time.Second)}
	if err := testwait.Receive(t, "the answer to the marker sent after the fenced forward", client.WindowUntil(nil).Request(markerHolder, marker, markerOpts)); err != nil {
		t.Fatalf("the marker sent after the fenced forward = %v, want it stored", err)
	}
	if n := held(markerHolder); n != 1 {
		t.Fatalf("the marker answered nil and the stream holds %d copies on %s, want 1", n, markerHolder)
	}
	if n := held(fencedHolder); n != 0 {
		t.Fatalf("the stream holds %d copies on %s of the forward the window's deadline fenced, want none", n, fencedHolder)
	}
}
