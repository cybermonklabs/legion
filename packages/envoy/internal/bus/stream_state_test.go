package bus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStreamStateUnchanged(t *testing.T) {
	t.Parallel()
	base := StreamState{Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), FirstSeq: 2, LastSeq: 5, Msgs: 3}
	otherZone := base
	otherZone.Created = base.Created.In(time.FixedZone("other", 3600))
	rows := []struct {
		name  string
		state StreamState
		want  bool
	}{
		{"same", base, true},
		{"same instant in another zone", otherZone, true},
		{"created", StreamState{Created: base.Created.Add(time.Second), FirstSeq: 2, LastSeq: 5, Msgs: 3}, false},
		{"first sequence", StreamState{Created: base.Created, FirstSeq: 3, LastSeq: 5, Msgs: 3}, false},
		{"last sequence", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 6, Msgs: 3}, false},
		{"messages", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 5, Msgs: 2}, false},
		{"unrelated metadata", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 5, Msgs: 3, Name: "other", MaxAge: time.Hour, FromLeader: true}, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := base.Unchanged(row.state); got != row.want {
				t.Errorf("Unchanged(%+v) = %t, want %t", row.state, got, row.want)
			}
		})
	}
}

// lostStreamRead starts a NATS server of the test's own whose JetStream store is in memory
// (testnats.StartOnMemoryFilesystem), so the consumer files the server writes as it creates a
// consumer wait on no disk, connects SessionConsumers to it through a relay that drops the first
// STREAM.INFO of the notification stream it is armed for, starts session A's read of the stream's
// identity on it, and returns once that read's request is out and dropped: a read whose answer
// will never come, on a connection that stays up. It returns the channel that read answers on: the
// clients wait as long as the test has left (answered), so that answer comes only at the test's
// give-up. The relay counts every STREAM.INFO the session consumers send, and their client reads
// the deployed stream's subjects with one each streamSubjectsRefresh (a minute), so that read is
// held off until after the binary's deadline (WithStreamSubjectsRefresh): the rows count only the
// reads of the stream's state.
func lostStreamRead(t *testing.T, options ...ConnectOption) (*SessionConsumers, *testnats.UnansweredRelay, <-chan error) {
	t.Helper()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t, append([]ConnectOption{WithStreamSubjectsRefresh(testwait.UntilGiveUp(t) + testwait.Margin)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)

	relay.Arm(1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	answered := make(chan error, 1)
	go func() {
		_, err := consumers.StreamID(ctx)
		answered <- err
	}()
	testnats.AwaitSent(t, relay, 1, "the session consumers' read of the stream", answered)
	return consumers, relay, answered
}

// ensureFresh creates sessionID's consumer, which the stream does not hold, under ctx: a create
// reads the stream's state (streamState) for its start.
func ensureFresh(ctx context.Context, consumers *SessionConsumers, sessionID string) error {
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
	if err == nil && !start.Created {
		err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
	}
	return err
}

// One session's stream read that the server never answers holds no other session's consumer
// create until that read ends. Session A's read is lost on a connection that stays up, so nothing
// ends it before its own wait; session B's registration creates its consumer, which joins the next
// read of the stream's state. That read starts once A's has been out sessionStreamReadOverlap
// rather than once A's ends, so B's create answers while A's read is still out: behind A's whole
// wait a registration ran out of its store budget and answered 503.
func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	t.Parallel()
	consumers, _, lost := lostStreamRead(t)

	ctx := testwait.Context(t)
	created := make(chan error, 1)
	go func() { created <- ensureFresh(ctx, consumers, "ses_create_behind_a_lost_read") }()
	testwait.UntilBeforeAnswer(t, "the create behind the lost stream read to answer", "the lost stream read", lost, func() (int, bool) {
		return len(created), len(created) > 0
	})
	if len(lost) != 0 {
		t.Fatal("the lost stream read had answered once the create behind it was in, want it still out")
	}
	if err := <-created; err != nil {
		t.Fatalf("the create behind the lost stream read did not answer while that read was still out: it ended with %v", err)
	}
}

// The overlap costs no read storm: a burst of creates for different sessions that all join while
// a read is out shares the one read that starts after it. Ten creates join behind a lost read and
// all answer while it is still out, and the relay counts exactly one stream read beside the lost
// one; a stream state read per create would send ten. The overlap runs on a clock of the row's
// (WithStreamReadOverlapClock) that it moves only once every create of the burst waits on the read
// behind the lost one, so a create that joins late on a loaded machine still joins that read.
func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	t.Parallel()
	const burst = 10
	overlap := clocktest.New(time.Now())
	consumers, relay, lost := lostStreamRead(t, WithStreamReadOverlapClock(overlap))
	overlap.AwaitArmedAt(t, "the lost stream read's overlap on the row's clock", overlap.Now().Add(sessionStreamReadOverlap))

	ctx := testwait.Context(t)
	created := make(chan error, burst)
	ids := make(chan uint64, burst)
	for i := range burst {
		go func() {
			ids <- goroutinetest.ID()
			created <- ensureFresh(ctx, consumers, fmt.Sprintf("ses_burst_behind_a_lost_read_%d", i))
		}()
	}
	headers := make([]string, burst)
	for i := range headers {
		headers[i] = fmt.Sprintf("goroutine %d ", testwait.Receive(t, "a create of the burst to start", ids))
	}
	testwait.Until(t, fmt.Sprintf("the %d creates of the burst to wait on the read behind the lost one (the last read is how many wait)", burst), func() (int, bool) {
		waiting := 0
		for _, trace := range goroutinetest.Traces() {
			for _, header := range headers {
				if strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*streamRead).wait(") {
					waiting++
				}
			}
		}
		return waiting, waiting == burst
	})
	overlap.Advance(sessionStreamReadOverlap)
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("the %d creates of the burst behind the lost stream read to answer", burst), "the lost stream read", lost, func() (int, bool) {
		return len(created), len(created) == burst
	})
	if len(lost) != 0 {
		t.Fatalf("the lost stream read had answered once the %d creates of the burst were in, want it still out", burst)
	}
	for i := range burst {
		if err := <-created; err != nil {
			t.Fatalf("create %d of the %d creates of the burst behind the lost stream read did not answer while that read was still out: it ended with %v", i, burst, err)
		}
	}
	if reads := relay.Sent() - 1; reads != 1 {
		t.Fatalf("a burst of %d creates behind a lost stream read sent %d stream reads, want 1 shared by all of them", burst, reads)
	}
}

// Client.StreamID answers the stream's identity (StreamIDMetadataKey), and ErrNoStreamID once the
// stream carries none, as SessionConsumers.StreamID answers it: a caller that names a cursor by
// the identity never takes "" for one. The same client answers the identity before the key is
// removed, which is the control that the read sees a stream's metadata at all. With "" answered for
// a stream with no identity, as the identity, the second read fails this test.
func TestClientStreamIDAnswersErrNoStreamIDForAStreamWithNoIdentity(t *testing.T) {
	t.Parallel()
	// The keeper puts the stream's identity back every defaultKeepInterval, which would undo the
	// removal below between the update and the second read, so it runs once an hour here.
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithKeepInterval(time.Hour))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	js := client.JS()
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	want := info.Config.Metadata[StreamIDMetadataKey]
	if id, err := client.StreamID(ctx); err != nil || id == "" || id != want {
		t.Fatalf("StreamID = %q, %v; want the stream's identity %q", id, err, want)
	}

	unidentified := info.Config
	unidentified.Metadata = maps.Clone(info.Config.Metadata)
	delete(unidentified.Metadata, StreamIDMetadataKey)
	if _, err := js.UpdateStream(&unidentified); err != nil {
		t.Fatalf("remove the stream's identity: %v", err)
	}
	if id, err := client.StreamID(ctx); !errors.Is(err, ErrNoStreamID) || id != "" {
		t.Fatalf("StreamID of a stream with no identity = %q, %v; want \"\" and ErrNoStreamID", id, err)
	}
}
