package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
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

type lostRead struct {
	consumers *SessionConsumers
	reads     *atomic.Int64
	answered  <-chan error
	overlap   *clocktest.Fake
	over      time.Time
}

func lostStreamRead(t *testing.T) lostRead {
	t.Helper()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	var streamReads atomic.Int64
	counted := testnats.StartPublishRewriteRelayOn(t, relay.URL(), streamInfoSubject, func(data []byte) ([]byte, error) {
		var request struct {
			Filter string `json:"subjects_filter"`
		}
		if len(data) != 0 {
			if err := json.Unmarshal(data, &request); err != nil {
				return nil, err
			}
		}
		if request.Filter == "" {
			streamReads.Add(1)
		}
		return data, nil
	})
	held, overlap := movedAtTheGiveUp(t, clocktest.New(time.Now())), clocktest.New(time.Unix(0, 0))
	consumers, err := ConnectSessionConsumers([]string{counted.URL()}, 0, nil, answered(t, WithClock(held), WithStreamReadOverlapClock(overlap))...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)
	streamReads.Store(0)

	relay.Arm(1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ended := make(chan error, 1)
	go func() {
		_, err := consumers.StreamID(ctx)
		ended <- err
	}()
	testnats.AwaitSent(t, relay, 1, "the session consumers' read of the stream", ended)
	if reads := streamReads.Load(); reads != 1 {
		t.Fatalf("the lost stream read sent %d unfiltered stream reads, want 1", reads)
	}
	over := time.Unix(0, 0).Add(sessionStreamReadOverlap)
	overlap.AwaitArmedAt(t, "the lost read's overlap", over)
	return lostRead{consumers: consumers, reads: &streamReads, answered: ended, overlap: overlap, over: over}
}

func (l lostRead) createsBehind(t *testing.T, creates int) {
	t.Helper()
	ctx := testwait.Context(t)
	begun, ended := make(chan uint64, creates), make(chan error, creates)
	for i := range creates {
		go func() {
			begun <- goroutinetest.ID()
			sessionID := fmt.Sprintf("ses_create_behind_a_lost_read_%d", i)
			start, err := l.consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
			if err == nil && !start.Created {
				err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
			}
			ended <- err
		}()
	}
	var ids []uint64
	for range creates {
		ids = append(ids, testwait.Receive(t, "a create to begin", begun))
	}
	testwait.Until(t, "every create to wait for a read of the stream", func() (int, bool) {
		waiting := 0
		for _, id := range ids {
			if trace, _ := goroutinetest.Trace(id); strings.Contains(trace, "(*streamRead).wait") {
				waiting++
			}
		}
		return waiting, waiting == creates
	})
	l.overlap.Set(l.over)
	for range creates {
		if err := testwait.Receive(t, "a create to answer while the lost read's clock stands still", ended); err != nil {
			t.Fatalf("a create behind a lost stream read: %v", err)
		}
	}
	requireNothingYet(t, l.answered, "the end of the lost read, whose clock stood still")
}

func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	t.Parallel()
	lostStreamRead(t).createsBehind(t, 1)
}

func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	t.Parallel()
	const burst = 10
	lost := lostStreamRead(t)
	lost.createsBehind(t, burst)
	if reads := lost.reads.Load() - 1; reads != 1 {
		t.Fatalf("a burst of %d creates behind a lost stream read sent %d unfiltered stream reads, want 1 shared by all of them", burst, reads)
	}
}

func TestAQueuedStreamReadStartsAt250MillisecondsWhileTheFirstReadIsLost(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	stored := publishStored(t, owner, contracts.LegacyAgentSubject("ses_queued_stream_read"), "stored before the lost read")
	info, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	want := sessionStreamState{id: info.Config.Metadata[StreamIDMetadataKey], firstSeq: stored, lastSeq: stored}
	if want.id == "" || stored == 0 {
		t.Fatalf("the stream has identity %q and stored sequence %d, want a nonempty identity and a stored message", want.id, stored)
	}

	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	t.Cleanup(relay.Cut)
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	start := time.Unix(0, 0)
	overlap := clocktest.New(start)
	client := &Client{
		name:                   t.Name(),
		clock:                  clocktest.TimeoutsAtGiveUp(t, clocktest.Held()),
		streamReadOverlapClock: overlap,
		lossAtOnce:             true,
		stopCh:                 make(chan struct{}),
	}
	consumers := sessionConsumersOn(client, 0, nil)
	var first, second *streamRead
	t.Cleanup(func() {
		for _, read := range []*streamRead{first, second} {
			if read != nil {
				testwait.ReceiveInCleanup(t, "the stream read to end after its connection closed", read.done)
			}
		}
		if !testwait.Holds(testwait.CleanupShare(), testwait.Poll, func() bool {
			consumers.streamMu.Lock()
			defer consumers.streamMu.Unlock()
			return !consumers.streamReading && consumers.streamNext == nil
		}) {
			t.Error("the shared stream-read loop did not stop after its connection closed")
		}
	})
	t.Cleanup(func() { closeClient(t, client) })
	if err := client.install(conn, false, true); err != nil {
		t.Fatalf("install the session-consumer connection without background stream reads: %v", err)
	}

	relay.Arm(1)
	first = consumers.joinStreamRead()
	testnats.AwaitSent(t, relay, 1, "the first shared stream read", first.done)
	requireNothingYet(t, first.done, "the first lost stream read")
	boundary := start.Add(250 * time.Millisecond)
	overlap.AwaitArmedAt(t, "the first lost read's overlap", boundary)

	second = consumers.joinStreamRead()
	if second == first {
		t.Fatal("the next shared stream read reused the lost read")
	}
	requireQueued := func(when string) {
		t.Helper()
		consumers.streamMu.Lock()
		pending, reading := consumers.streamNext, consumers.streamReading
		consumers.streamMu.Unlock()
		if pending != second || !reading {
			t.Fatalf("%s: pending read = %p, loop running = %t, want the second read %p queued behind the lost read", when, pending, reading, second)
		}
		requireNothingYet(t, first.done, "the first lost stream read")
		requireNothingYet(t, second.done, "the queued second stream read")
		if sent := relay.Sent(); sent != 1 {
			t.Fatalf("%s: the relay counted %d stream requests, want only the first lost request", when, sent)
		}
	}
	requireQueued("before advancing the overlap clock")
	standJustBefore(t, overlap, boundary, "the first lost read's overlap")
	requireQueued("one nanosecond before 250 ms")

	overlap.Set(boundary)
	testnats.AwaitSent(t, relay, 2, "the second shared stream read", first.done)
	requireNothingYet(t, first.done, "the first lost stream read after the second wire request")
	testwait.Receive(t, "the queued second stream read to complete at 250 ms", second.done)
	state, err := second.wait(testwait.Context(t))
	if err != nil || state != want {
		t.Fatalf("the queued second read returned %+v, %v, want the real stream state %+v", state, err, want)
	}
	consumers.streamMu.Lock()
	pending := consumers.streamNext
	consumers.streamMu.Unlock()
	if pending != nil {
		t.Fatalf("the pending read after the second read completed = %p, want none", pending)
	}
	if sent := relay.Sent(); sent != 2 {
		t.Fatalf("the relay counted %d stream requests, want the lost first request and the successful second request", sent)
	}
	if now := overlap.Now(); !now.Equal(boundary) {
		t.Fatalf("the overlap clock is at %s, want it held at %s", now, boundary)
	}
	requireNothingYet(t, first.done, "the first lost stream read after the second read completed")
}

func TestClientStreamIDAnswersErrNoStreamIDForAStreamWithNoIdentity(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithKeepInterval(time.Hour))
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

const holeFixtureFile = "stream-info-num-deleted-v" + capturedServerVersion + ".json"

type holeFixture struct {
	Capture string          `json:"capture"`
	Server  string          `json:"server"`
	Stored  []uint64        `json:"stored"`
	Deleted uint64          `json:"deleted"`
	Reply   json.RawMessage `json:"reply"`
}

// TestCaptureTheStreamInfoAnswerWithAHole writes holeFixtureFile under -capture, and skips
// without it: the notification stream's info, as the module's nats-server answers the read
// SessionConsumers makes (readStreamState), once a DeleteMsg removed one of three messages from
// inside the stream, so the answer counts that hole (num_deleted) between the first sequence and
// the last.
func TestCaptureTheStreamInfoAnswerWithAHole(t *testing.T) {
	t.Parallel()
	if !*captureFixtures {
		t.Skip("writes testdata/" + holeFixtureFile + " under -capture")
	}
	owner, _ := sessionConsumersOnStream(t)
	var stored []uint64
	for i := range 3 {
		stored = append(stored, publishStored(t, owner, contracts.LegacyAgentSubject("ses_hole"), fmt.Sprintf("stored %d", i)))
	}
	if err := owner.JS().DeleteMsg(Stream, stored[1]); err != nil {
		t.Fatalf("delete %d: %v", stored[1], err)
	}
	conn := owner.Connection()
	reply, err := conn.RequestWithContext(rowWait(t), streamInfoSubject, nil)
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	if state, _, err := decodeStreamState(reply.Data); err != nil || state.numDeleted != 1 {
		t.Fatalf("the answer %s decodes as %+v, %v; want one message deleted from inside the stream", reply.Data, state, err)
	}
	writeFixture(t, conn, holeFixtureFile, holeFixture{
		Capture: "go test -count=1 -run '^TestCaptureTheStreamInfoAnswerWithAHole$' ./internal/bus/ -capture",
		Server:  capturedServer,
		Stored:  stored,
		Deleted: stored[1],
		Reply:   json.RawMessage(reply.Data),
	})
}

// The stream state SessionConsumers reads (decodeStreamState, readStreamState's decode) counts the
// messages deleted from inside the stream, as the captured answer of the module's nats-server
// reports them (holeFixtureFile), beside the stream's identity and its first and last sequences:
// one deleted of three stored, the first and the last still held.
func TestTheStreamStateReadsItsNumberOfHoles(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", holeFixtureFile))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture holeFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	if len(fixture.Stored) != 3 || fixture.Deleted != fixture.Stored[1] {
		t.Fatalf("the fixture stored %v and deleted %d, want three messages and the middle one deleted", fixture.Stored, fixture.Deleted)
	}
	var captured natsgo.StreamInfo
	if err := json.Unmarshal(fixture.Reply, &captured); err != nil {
		t.Fatalf("decode the fixture's stream info: %v", err)
	}
	state, _, err := decodeStreamState(fixture.Reply)
	if err != nil {
		t.Fatalf("decode the captured answer: %v", err)
	}
	want := sessionStreamState{id: captured.Config.Metadata[StreamIDMetadataKey], firstSeq: fixture.Stored[0], lastSeq: fixture.Stored[2], numDeleted: 1}
	if state.id == "" || state != want {
		t.Fatalf("the captured answer decodes as %+v, want %+v with the stream's identity", state, want)
	}
}
