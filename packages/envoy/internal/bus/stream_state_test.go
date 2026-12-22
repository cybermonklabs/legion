package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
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

// streamReadBehindALostOne bounds a create that joins the stream's state behind a read the server
// never answers: the overlap bound, a create's few round trips and room for a loaded test
// machine, and inside the 3.5 s store budget of the registration that makes it. It has no room
// for the node's disk: the rows that hold it run on a server whose store is in memory
// (lostStreamRead), so the consumer's files the server writes as it creates the consumer wait on
// no disk.
const streamReadBehindALostOne = time.Second

// lostStreamRead starts a NATS server of the test's own whose JetStream store is in memory
// (testnats.StartOnMemoryFilesystem), connects SessionConsumers to it through a relay that drops
// the first STREAM.INFO of the notification stream it is armed for, starts session A's read of the
// stream's identity on it, and returns once that read's request is out and dropped: a read whose
// answer will never come, on a connection that stays up. The server writes a consumer's files to
// its store as it creates the consumer, and on a disk a loaded node's write-back can hold that
// create for hundreds of milliseconds; in memory, a row's wall-clock bound holds the client's wait
// and the row's own calls, not the node's disk.
func lostStreamRead(t *testing.T) (*SessionConsumers, *testnats.UnansweredRelay) {
	t.Helper()
	_, uri := testnats.StartOnMemoryFilesystem(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil)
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
	return consumers, relay
}

// ensureFresh creates sessionID's consumer, which the stream does not hold, and reports how long
// that took: a create reads the stream's state (streamState) for its start.
func ensureFresh(consumers *SessionConsumers, sessionID string) (time.Duration, error) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*sessionStreamReadWait)
	defer cancel()
	start, err := consumers.Ensure(ctx, sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0)
	if err == nil && !start.Created {
		err = fmt.Errorf("Ensure of a session with no consumer = %+v, want it created", start)
	}
	return time.Since(started), err
}

// One session's stream read that the server never answers holds no other session's consumer
// create for more than the overlap bound. Session A's read is lost on a connection that stays
// up, so nothing ends it before its 5 s wait; session B's registration creates its consumer,
// which joins the next read of the stream's state. That read starts once A's has been out
// sessionStreamReadOverlap rather than once A's times out, so B's create answers inside
// streamReadBehindALostOne, as a registration's store budget needs: behind A's whole wait it ran
// out of that budget and answered 503. The server's store is in memory (lostStreamRead), so the
// bound holds B's wait behind A's read and the create's own calls, not the node's disk under the
// consumer's files the server writes.
//
//nolint:paralleltest // the create must answer within streamReadBehindALostOne (1 s), a wall-clock bound.
func TestALostStreamReadHoldsAnotherSessionsCreateOnlyForTheOverlap(t *testing.T) {
	consumers, _ := lostStreamRead(t)

	took, err := ensureFresh(consumers, "ses_create_behind_a_lost_read")
	if err != nil {
		t.Fatalf("a create behind a lost stream read: %v", err)
	}
	if took > streamReadBehindALostOne {
		t.Fatalf("a create behind a lost stream read took %s, want within %s: the next read must not wait out the lost one",
			took.Round(time.Millisecond), streamReadBehindALostOne)
	}
}

// The overlap bound costs no read storm: a burst of creates for different sessions that all join
// while a read is out shares the one read that starts after it. Ten creates join behind a lost
// read within the bound, and the relay counts exactly one stream read beside the lost one; a
// stream state read per create would send ten. The server's store is in memory (lostStreamRead),
// so each create's bound holds its wait behind A's read and its own calls, not the node's disk
// under the ten consumers' files the server writes.
//
//nolint:paralleltest // each create of the burst must answer within streamReadBehindALostOne (1 s), a wall-clock bound.
func TestABurstOfCreatesBehindALostStreamReadSharesOneRead(t *testing.T) {
	const burst = 10
	consumers, relay := lostStreamRead(t)

	var wg sync.WaitGroup
	errs := make([]error, burst)
	took := make([]time.Duration, burst)
	for i := range burst {
		wg.Go(func() { took[i], errs[i] = ensureFresh(consumers, fmt.Sprintf("ses_burst_behind_a_lost_read_%d", i)) })
	}
	wg.Wait()

	for i := range burst {
		if errs[i] != nil {
			t.Fatalf("create %d of the burst: %v", i, errs[i])
		}
		if took[i] > streamReadBehindALostOne {
			t.Fatalf("create %d of the burst took %s, want within %s", i, took[i].Round(time.Millisecond), streamReadBehindALostOne)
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

// holeFixtureFile holds the stream info answer TestCaptureTheStreamInfoAnswerWithAHole writes and
// TestTheStreamStateReadsItsNumberOfHoles reads.
const holeFixtureFile = "stream-info-num-deleted-v" + capturedServerVersion + ".json"

// holeFixture is holeFixtureFile: the command that captures it and the server it ran against, the
// sequences the capture stored and the one it deleted, then the server's answer to
// $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS.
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
