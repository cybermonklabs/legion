package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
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
		{"last message written again after a loss", StreamState{Created: base.Created, FirstSeq: 2, LastSeq: 5, Msgs: 3, LastTime: base.Created.Add(time.Minute)}, false},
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

func lostStreamRead(t *testing.T) (consumers *SessionConsumers, streamReads *atomic.Int64, overlap *clocktest.Fake, lost <-chan error) {
	t.Helper()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	streamReads = new(atomic.Int64)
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
	overlap = clocktest.New(time.Unix(0, 0))
	consumers, err = ConnectSessionConsumers([]string{counted.URL()}, 0, nil, answered(t,
		WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())), WithStreamReadOverlapClock(overlap), WithStreamSubjectsRefresh(time.Hour))...)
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
	overlap.AwaitArmedAt(t, "the lost stream read's overlap", overlap.Now().Add(sessionStreamReadOverlap))
	return consumers, streamReads, overlap, ended
}

func ensureFresh(ctx context.Context, consumers *SessionConsumers, sessionID string) error {
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
	if err == nil && !start.Created {
		err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
	}
	return err
}

func createBehindALostStreamRead(t *testing.T, sessionIDs ...string) (reads int64) {
	t.Helper()
	consumers, streamReads, overlap, lost := lostStreamRead(t)
	ctx := testwait.Context(t)
	ids, created := make(chan uint64, len(sessionIDs)), make(chan error, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		go func() {
			ids <- goroutinetest.ID()
			created <- ensureFresh(ctx, consumers, sessionID)
		}()
	}
	creating := make([]string, len(sessionIDs))
	for i := range creating {
		creating[i] = fmt.Sprintf("goroutine %d [", testwait.Receive(t, "a create to start", ids))
	}
	// A create that joined only once the overlap had passed would take a stream read of its own.
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("all %d creates to wait on the stream read behind the lost one", len(sessionIDs)), "a create", created, func() (int, bool) {
		waiting := 0
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, ".(*streamRead).wait(") && slices.ContainsFunc(creating, func(header string) bool { return strings.HasPrefix(trace, header) }) {
				waiting++
			}
		}
		return waiting, waiting == len(creating)
	})
	overlap.Advance(sessionStreamReadOverlap)
	for range sessionIDs {
		if err := testwait.Receive(t, "a create to answer while the stream read before it is still lost", created); err != nil {
			t.Fatalf("a create behind a lost stream read: %v", err)
		}
	}
	requireNothingYet(t, lost, "the lost stream read")
	return streamReads.Load() - 1
}

func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	t.Parallel()
	createBehindALostStreamRead(t, "ses_create_behind_a_lost_read")
}

func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	t.Parallel()
	burst := make([]string, 10)
	for i := range burst {
		burst[i] = fmt.Sprintf("ses_burst_behind_a_lost_read_%d", i)
	}
	if reads := createBehindALostStreamRead(t, burst...); reads != 1 {
		t.Fatalf("a burst of %d creates behind a lost stream read sent %d unfiltered stream reads, want 1 shared by all of them", len(burst), reads)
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
	want := sessionStreamState{id: info.Config.Metadata[StreamIDMetadataKey], created: info.Created, firstSeq: stored, lastSeq: stored,
		lastTime: info.State.LastTime, messages: info.State.Msgs, bytes: info.State.Bytes,
		copies: info.Config.Replicas, epoch: StreamEpoch(info.Created)}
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
	want.at, want.stored = state.at, state.stored
	if err != nil || state.at.IsZero() || state != want {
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
	if state, err := decodeStreamState(reply.Data); err != nil || state.numDeleted != 1 {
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
// reports them (holeFixtureFile), beside the stream's identity, its first and last sequences, its
// last store time and its message and byte counts: one deleted of three stored, the first and the
// last still held.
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
	state, err := decodeStreamState(fixture.Reply)
	if err != nil {
		t.Fatalf("decode the captured answer: %v", err)
	}
	want := sessionStreamState{
		id: captured.Config.Metadata[StreamIDMetadataKey], created: captured.Created, firstSeq: fixture.Stored[0], lastSeq: fixture.Stored[2], numDeleted: 1,
		lastTime: captured.State.LastTime, messages: captured.State.Msgs, bytes: captured.State.Bytes,
		copies: captured.Config.Replicas, epoch: StreamEpoch(captured.Created), at: state.at,
	}
	if want.lastTime.IsZero() || want.messages != 2 || want.bytes == 0 {
		t.Fatalf("the captured answer %s holds no last store time, %d messages and %d bytes; want a time, 2 messages and some bytes", fixture.Reply, want.messages, want.bytes)
	}
	if state.id == "" || state.at.IsZero() || state != want {
		t.Fatalf("the captured answer decodes as %+v, want %+v with the stream's identity", state, want)
	}
}
