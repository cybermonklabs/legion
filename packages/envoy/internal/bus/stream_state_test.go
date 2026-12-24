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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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

func lostStreamRead(t *testing.T, options ...ConnectOption) (*SessionConsumers, *testnats.UnansweredRelay, <-chan error) {
	t.Helper()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)

	relay.ArmOwnInbox(1)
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

// If this test fails because it is brittle, delete it.
func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	t.Parallel()
	overlap := clocktest.New(time.Now())
	consumers, _, lost := lostStreamRead(t, WithStreamReadOverlapClock(overlap))
	overlap.AwaitArmedAt(t, "the lost stream read's overlap on the row's clock", overlap.Now().Add(sessionStreamReadOverlap))
	created := createWaitingBehindALostRead(t, consumers, "the create behind the lost stream read", "ses_create_behind_a_lost_read")
	overlap.Advance(sessionStreamReadOverlap)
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

// If this test fails because it is brittle, delete it.
func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	t.Parallel()
	const burst = 10
	overlap := clocktest.New(time.Now())
	consumers, relay, lost := lostStreamRead(t, WithStreamReadOverlapClock(overlap))
	overlap.AwaitArmedAt(t, "the lost stream read's overlap on the row's clock", overlap.Now().Add(sessionStreamReadOverlap))

	sessionIDs := make([]string, burst)
	for i := range sessionIDs {
		sessionIDs[i] = fmt.Sprintf("ses_burst_behind_a_lost_read_%d", i)
	}
	created := createWaitingBehindALostRead(t, consumers, fmt.Sprintf("the %d creates of the burst", burst), sessionIDs...)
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

func TestClientStreamIDAnswersErrNoStreamIDForAStreamWithNoIdentity(t *testing.T) {
	t.Parallel()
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

func createWaitingBehindALostRead(t *testing.T, consumers *SessionConsumers, what string, sessionIDs ...string) <-chan error {
	t.Helper()
	ctx := testwait.Context(t)
	created := make(chan error, len(sessionIDs))
	ids := make(chan uint64, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		go func() {
			ids <- goroutinetest.ID()
			created <- ensureFresh(ctx, consumers, sessionID)
		}()
	}
	headers := make([]string, len(sessionIDs))
	for i := range headers {
		headers[i] = fmt.Sprintf("goroutine %d ", testwait.Receive(t, what+" to start", ids))
	}
	testwait.UntilBeforeAnswer(t, what+" to wait on the read behind the lost one (the last read is how many wait)", "a create", created, func() (int, bool) {
		waiting := 0
		for _, trace := range goroutinetest.Traces() {
			for _, header := range headers {
				if strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*streamRead).wait(") {
					waiting++
				}
			}
		}
		return waiting, waiting == len(headers)
	})
	return created
}

func ensureFresh(ctx context.Context, consumers *SessionConsumers, sessionID string) error {
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
	if err == nil && !start.Created {
		err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
	}
	return err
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
	state, err := decodeStreamState(fixture.Reply)
	if err != nil {
		t.Fatalf("decode the captured answer: %v", err)
	}
	want := sessionStreamState{id: captured.Config.Metadata[StreamIDMetadataKey], firstSeq: fixture.Stored[0], lastSeq: fixture.Stored[2], numDeleted: 1}
	if state.id == "" || state != want {
		t.Fatalf("the captured answer decodes as %+v, want %+v with the stream's identity", state, want)
	}
}
