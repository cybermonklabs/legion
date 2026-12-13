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

// lostRead is a read of the stream's state that the server never answers, on a SessionConsumers
// client whose own clock only the row moves (lostStreamRead).
type lostRead struct {
	consumers *SessionConsumers
	relay     *testnats.UnansweredRelay
	// clock is the client's own clock (WithClock), on which the lost read's wait (sendStreamRead)
	// and the overlap behind it (readStreamStates) run: a fake that stands at the lost read's start
	// until the row moves it.
	clock *clocktest.Fake
	// overlapEnds is the moment on clock at which the lost read has been out
	// sessionStreamReadOverlap: the deadline readStreamStates arms the overlap for.
	overlapEnds time.Time
	// ended closes once the lost read's call (SessionConsumers.StreamID) has returned, which,
	// before the row ends, is once the lost read has ended.
	ended <-chan struct{}
}

// lostStreamRead starts a NATS server of the test's own, connects SessionConsumers to it through a
// relay that drops the first STREAM.INFO of the notification stream it is armed for, starts
// session A's read of the stream's identity on it, and returns once that read's request is out and
// dropped: a read whose answer will never come, on a connection that stays up. Both clients'
// JetStream requests and starts wait to the test's give-up (answered). The owner's setup uses a
// separate stationary WithClock fake, wrapped by movedAtTheGiveUp. The consumers' client takes
// a fake for its own clock (WithClock) that stands at the lost read's start, so that read's wait,
// the time left to the give-up, and the overlap behind it each end only where the row moves the
// fake, or at the give-up (movedAtTheGiveUp). Its reads of the deployed stream's subjects tick on
// the same fake (WithStreamSubjectsRefreshClock), whose minute the row never moves it through, so
// none of them adds a send to the relay's count.
func lostStreamRead(t *testing.T) lostRead {
	t.Helper()
	_, uri := testnats.Start(t)
	ownerClock := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	owner, err := ConnectLettingRetries(t, ConnectOwningStream, []string{uri}, answered(t, WithClock(ownerClock))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	start := time.Now()
	fake := movedAtTheGiveUp(t, clocktest.New(start))
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t, WithClock(fake), WithStreamSubjectsRefreshClock(fake))...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)

	relay.Arm(1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = consumers.StreamID(ctx)
	}()
	awaitRelaySent(t, relay, 1)
	return lostRead{consumers: consumers, relay: relay, clock: fake, overlapEnds: start.Add(sessionStreamReadOverlap), ended: ended}
}

// ensureFresh creates sessionID's consumer, which the stream does not hold, within ctx: a create
// reads the stream's state (streamState) for its start. It answers an error, too, when Ensure
// created no consumer.
func ensureFresh(ctx context.Context, consumers *SessionConsumers, sessionID string) error {
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
	if err == nil && !start.Created {
		err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
	}
	return err
}

// pendingCreate is a create of a session's consumer that a row started (startCreate): the session,
// the goroutine that makes the create (goroutinetest.ID) and the channel its answer comes on.
type pendingCreate struct {
	sessionID string
	goroutine uint64
	answer    <-chan error
}

// startCreate starts ensureFresh for sessionID on a goroutine of its own, within the test's give-up
// (testwait.Context), and returns once that goroutine has named itself.
func startCreate(t *testing.T, consumers *SessionConsumers, sessionID string) pendingCreate {
	t.Helper()
	ctx := testwait.Context(t)
	ids := make(chan uint64, 1)
	answer := make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		answer <- ensureFresh(ctx, consumers, sessionID)
	}()
	id := testwait.Receive(t, "the goroutine of the create of "+sessionID+" to name itself", ids)
	return pendingCreate{sessionID: sessionID, goroutine: id, answer: answer}
}

// awaitJoinedTheNextRead waits until each of creates waits on the stream read that starts after the
// lost one: its goroutine is in streamRead.wait under create, read from one dump of every goroutine
// (goroutinetest.Traces). A create enters that wait only once joinStreamRead has handed it the next
// read, and that read starts only once the lost one answers, which it never does, or the client's
// clock reaches the overlap's end, where only the row moves it, so a create found there waits on
// that read until the row's move. A create that answers first fails the row (requireUnanswered).
func awaitJoinedTheNextRead(t *testing.T, creates []pendingCreate) {
	t.Helper()
	what := fmt.Sprintf("each of %d creates to wait on the stream read behind the lost one, in streamRead.wait under create (the last read is the first create not there)", len(creates))
	testwait.Until(t, what, func() (string, bool) {
		requireUnanswered(t, creates)
		traces := goroutinetest.Traces()
		for _, create := range creates {
			trace := traceOf(traces, create.goroutine)
			if !strings.Contains(trace, "/internal/bus.(*SessionConsumers).create(") || !strings.Contains(trace, "/internal/bus.(*streamRead).wait(") {
				return "the create of " + create.sessionID + ": " + trace, false
			}
		}
		return "each create in streamRead.wait under create", true
	})
}

// traceOf is the trace of the goroutine numbered id (goroutinetest.ID) in traces, one dump of every
// goroutine, or a text saying the dump holds none, once that goroutine has returned.
func traceOf(traces []string, id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range traces {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return fmt.Sprintf("no goroutine %d in the dump: it has returned", id)
}

// requireUnanswered fails the row once any of creates has answered while the client's clock still
// stands before the overlap's end: such a create waited on no read behind the lost one.
func requireUnanswered(t *testing.T, creates []pendingCreate) {
	t.Helper()
	for _, create := range creates {
		select {
		case err := <-create.answer:
			t.Fatalf("the create of %s answered (%v) before the client's clock passed the overlap: it waited on no stream read behind the lost one", create.sessionID, err)
		default:
		}
	}
}

// requireCreatedBeforeTheLostReadEnded receives each of creates' answers, requires each created,
// and requires that the lost read has not ended once they all have: its wait runs on the client's
// clock, which the row moved to the overlap's end and no further, so the creates were answered by
// the read the overlap started and not by one that waited the lost read out.
func requireCreatedBeforeTheLostReadEnded(t *testing.T, lost lostRead, creates []pendingCreate) {
	t.Helper()
	for _, create := range creates {
		if err := testwait.Receive(t, "the answer of the create of "+create.sessionID+" once the client's clock passed the overlap", create.answer); err != nil {
			t.Fatalf("the create of %s behind a lost stream read: %v", create.sessionID, err)
		}
	}
	select {
	case <-lost.ended:
		t.Fatal("the lost stream read ended before the creates behind it were answered: they waited it out rather than for the overlap")
	default:
	}
}

// One session's stream read that the server never answers holds no other session's consumer
// create for longer than the overlap. Session A's read is lost on a connection that stays up, so
// nothing ends it before its wait (the bus's 5 s, the test's give-up here); session B's
// registration creates its consumer, which joins the next read of the stream's state. That read
// starts once A's has been out sessionStreamReadOverlap rather than once A's wait ends, which a
// registration, whose store work has a budget of 3.5 s, cannot wait out.
//
// A's wait and the overlap both run on the client's clock, a fake only the row moves
// (lostStreamRead), so the row sets their order itself. It waits until the overlap is armed on the
// fake and B's create waits on the next read, requires B unanswered, and moves the fake to the
// overlap's end and no further: B's create is then answered by the read the overlap started, and
// A's wait, far ahead on the fake, has not ended when it is.
func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	t.Parallel()
	lost := lostStreamRead(t)
	lost.clock.AwaitArmedAt(t, "the overlap behind the lost stream read, on the client's clock (readStreamStates)", lost.overlapEnds)

	creates := []pendingCreate{startCreate(t, lost.consumers, "ses_create_behind_a_lost_read")}
	awaitJoinedTheNextRead(t, creates)
	requireUnanswered(t, creates)
	lost.clock.Set(lost.overlapEnds)
	requireCreatedBeforeTheLostReadEnded(t, lost, creates)
}

// The overlap costs no read storm: a burst of creates for different sessions that all join while
// a read is out shares the one read that starts after it. Ten creates wait on the read behind a
// lost one before the row moves the client's clock, a fake only it moves (lostStreamRead), to the
// overlap's end, so no read starts before every create of the burst waits on the shared one. Each
// is then created before the lost read has ended, and the relay counts exactly one stream read
// beside the lost one; a stream state read per create would send ten.
func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	t.Parallel()
	const burst = 10
	lost := lostStreamRead(t)
	lost.clock.AwaitArmedAt(t, "the overlap behind the lost stream read, on the client's clock (readStreamStates)", lost.overlapEnds)

	creates := make([]pendingCreate, burst)
	for i := range creates {
		creates[i] = startCreate(t, lost.consumers, fmt.Sprintf("ses_burst_behind_a_lost_read_%d", i))
	}
	awaitJoinedTheNextRead(t, creates)
	requireUnanswered(t, creates)
	lost.clock.Set(lost.overlapEnds)
	requireCreatedBeforeTheLostReadEnded(t, lost, creates)
	if reads := lost.relay.Sent() - 1; reads != 1 {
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
	// The keeper puts the stream's identity back at each of its passes, which would undo the
	// removal below between the update and the second read, so its period runs on a clock nobody
	// moves (keptOnFake) and no pass comes.
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, keptOnFake())...)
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
