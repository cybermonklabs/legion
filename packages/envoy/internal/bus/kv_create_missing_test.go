package bus

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// serverJetStream is a connection to uri and a JetStream context on it, opened with the MaxWait the
// listener and Dispatch open theirs with.
func serverJetStream(t *testing.T, uri string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(RequestTimeout))
	if err != nil {
		t.Fatalf("open JetStream on %s: %v", uri, err)
	}
	return conn, js
}

// A create-only open creates a missing copied bucket with the configuration CreateCopiedBucket
// creates it with, and answers with a handle that reads and writes its keys. Each runs on a server
// of its own, so the two streams are compared whole.
func TestCreateMissingCopiedBucketCreatesWhatCreateCopiedBucketCreates(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	streamOf := func(create func(context.Context, *nats.Conn, nats.JetStreamContext, string, int) (KeyValue, error)) (nats.StreamConfig, KeyValue) {
		_, uri := testnats.Start(t)
		conn, js := serverJetStream(t, uri)
		kv, err := create(t.Context(), conn, js, SessionBucket, 1)
		if err != nil {
			t.Fatalf("create %s: %v", SessionBucket, err)
		}
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		return info.Config, kv
	}
	want, _ := streamOf(CreateCopiedBucket)
	got, kv := streamOf(CreateMissingCopiedBucket)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CreateMissingCopiedBucket made %+v\nCreateCopiedBucket makes %+v", got, want)
	}
	if _, err := kv.Put("session-1", []byte("held")); err != nil {
		t.Fatalf("write a key through the handle: %v", err)
	}
	if entry, err := kv.Get("session-1"); err != nil || string(entry.Value()) != "held" {
		t.Fatalf("read the key back through the handle: %v, %v", entry, err)
	}
}

// A create-only open of a bucket its lookup finds answers ErrBucketExists, named for the lookup, and
// leaves the bucket as it is: on a three-member cluster, a bucket of one copy opened at three is
// neither raised nor written at all. The control is CreateCopiedBucket on the same bucket, which
// raises it to three with a stream update, so the reading and the watch both see a change when there
// is one.
func TestCreateMissingCopiedBucketLeavesABucketItFindsAsItIs(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	cluster := testnats.StartCluster(t, 3)
	uri := cluster.Servers[0].URL()
	conn, js := serverJetStream(t, uri)
	config, _ := CopiedBucketConfig(SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket at one copy: %v", err)
	}
	before, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	writes := testnats.WatchStreamWrites(t, uri, "DELETE", "PURGE")

	_, err = CreateMissingCopiedBucket(t.Context(), conn, js, SessionBucket, 3)
	if !errors.Is(err, ErrBucketExists) || !strings.Contains(err.Error(), stream+" STREAM.INFO") {
		t.Fatalf("a create-only open of a bucket its lookup finds = %v, want ErrBucketExists named for the lookup", err)
	}
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the create-only open wrote %v", got)
	}
	after, err := js.StreamInfo(stream)
	if err != nil || after.Config.Replicas != 1 || !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) {
		t.Fatalf("the bucket after the create-only open: %v, %+v; want it as it was, %+v", err, after, before)
	}

	if _, err := CreateCopiedBucket(t.Context(), conn, js, SessionBucket, 3); err != nil {
		t.Fatalf("control: CreateCopiedBucket of the bucket at three copies: %v", err)
	}
	if got := writes.Take(t); len(got) != 1 || got[0] != "$JS.API.STREAM.UPDATE."+stream {
		t.Fatalf("control: CreateCopiedBucket wrote %v, want the update that raises the copies", got)
	}
	if raised, err := js.StreamInfo(stream); err != nil || raised.Config.Replicas != 3 {
		t.Fatalf("control: the bucket after CreateCopiedBucket: %v, %+v; want three copies", err, raised)
	}
}

// A create-only open whose create the server answers "stream name already in use" - another client
// made the bucket between its lookup and its create, with another configuration - answers
// ErrBucketExists named for the create, at once, with no handle: it neither waits a member out
// for that bucket nor opens it. The member here answers the lookup, and the create's read of the
// stream after that answer (createBucketStream), as one that has not applied the other client's
// create does, and sends the create to the server, which answers it as the cluster does
// (behindMember). The control is CreateCopiedBucket with the same member, which waits the member
// out and opens the bucket. A member whose misses were not all taken would hold nothing: the open
// never met the member behind.
func TestCreateMissingCopiedBucketRefusesABucketItsCreateFindsInUse(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	_, uri := testnats.Start(t)
	conn, js := serverJetStream(t, uri)
	config, _ := CopiedBucketConfig(SessionBucket, 1)
	// Another configuration: two values a key, where the session bucket keeps one. The server
	// answers a create equal to the stream it holds as made, and this one "already in use".
	config.History = 2
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket another client made: %v", err)
	}

	// The lookup and the create's read of the stream.
	member := &behindMember{JetStreamContext: js}
	member.misses.Store(2)
	start := time.Now()
	kv, err := CreateMissingCopiedBucket(t.Context(), conn, member, SessionBucket, 1)
	waited := time.Since(start)
	if !errors.Is(err, ErrBucketExists) || !errors.Is(err, nats.ErrStreamNameAlreadyInUse) || !strings.Contains(err.Error(), stream+" create") || kv.Opened() {
		t.Fatalf("a create-only open whose create is answered \"already in use\" = %v (handle opened: %t), want ErrBucketExists named for the create and no handle", err, kv.Opened())
	}
	if waited >= refusalWait {
		t.Fatalf("the refusal took %s, want it answered within %s rather than waited out", waited.Round(time.Millisecond), refusalWait)
	}
	if creates := member.created(); len(creates) != 1 || !errors.Is(creates[0], nats.ErrStreamNameAlreadyInUse) {
		t.Fatalf("the create-only open's creates were answered %v, want one answered %v", creates, nats.ErrStreamNameAlreadyInUse)
	}
	if left := member.misses.Load(); left != 0 {
		t.Fatalf("the member was behind for %d reads the create-only open never made, so this row holds nothing", left)
	}

	// The lookup, the create's read of the stream and the lookup after the create.
	control := &behindMember{JetStreamContext: js}
	control.misses.Store(3)
	kv, err = CreateCopiedBucket(t.Context(), conn, control, SessionBucket, 1)
	if err != nil || kv.Bucket() != SessionBucket {
		t.Fatalf("control: CreateCopiedBucket with the same member = %v, want the bucket opened", err)
	}
	if left := control.misses.Load(); left != 0 {
		t.Fatalf("control: the member was behind for %d reads CreateCopiedBucket never made", left)
	}
}

// A create-only open whose create draws no answer sends it again and creates the bucket, as
// CreateCopiedBucket does (TestAnUnansweredBucketCreateIsSentAgainAndTheStartGoesOn): the first
// create never reaches the server, so the bucket is the second create's, and the handle on it reads
// the bucket's stream. The lost create waits its own RequestTimeout on the row's clock
// (fakeWaitJetStream), which the row moves there once the relay has seen the create.
func TestAnUnansweredCreateOfAMissingCopiedBucketIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), createSubject(SessionBucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return CreateMissingCopiedBucket(t.Context(), conn, js, SessionBucket, 1)
	})
	awaitSent(t, relay, 1, "the create-only open's first create, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost create's wait")
	kv, err := opened.await(t, "the create-only open to go on once the lost create's wait passed")
	if err != nil {
		t.Fatalf("a create-only open whose first create drew no answer = %v, want the bucket created", err)
	}
	if _, err := kv.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle: %v", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that made the bucket", sends)
	}
}

// A create-only open's waits on the cluster run on the clock of the client that owns its
// connection, as EnsureKeyValue's do (withWaitClock, ownClock): its lookup of the bucket is a read,
// given up at its read limit, firstReadLimit, on that clock, and sent again. The relay drops the
// first lookup, and the row moves the client's clock to that lookup's read limit once the relay has
// seen it, and nowhere else, so the open goes on only through that limit. An open whose waits ran
// on the wall clock arms nothing on the client's clock, and the row fails naming the lost lookup's
// read limit.
func TestAnUnansweredLookupOfAMissingCopiedBucketIsSentAgainOnTheClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(SessionBucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })

	relay.Arm(1)
	created := runCall(func() (KeyValue, error) {
		return CreateMissingCopiedBucket(t.Context(), conn, js, SessionBucket, 1)
	})
	awaitSent(t, relay, 1, "the create-only open's first lookup, which the relay drops")
	moveTo(t, fake, start.Add(firstReadLimit), "the lost lookup's read limit, on the client's clock")
	kv, err := created.await(t, "the create-only open to go on once the lost lookup's read limit passed")
	if err != nil {
		t.Fatalf("a create-only open whose first lookup drew no answer = %v, want the bucket created", err)
	}
	// Four reads ride the bucket's STREAM.INFO up to here: the lost lookup, the lookup that found
	// no bucket, the lookup after the create, which found it, and the handle open. The stream read
	// below is a fifth.
	if sends := relay.Sent(); sends != 4 {
		t.Fatalf("reads of the bucket's stream sent = %d, want 4: the lost lookup, the one that found no bucket, the one after the create, and the handle open", sends)
	}
	if _, err := kv.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle: %v", err)
	}
}

// A create-only open answers with a handle only once the member answering has applied its create
// (awaitBucketApplied): a clustered create is answered once the metadata group commits it, and a
// member that has not applied it yet answers a read of the bucket's stream "stream not found"
// (bucketAppliedInterval). The relay passes the lookup, and sends the first lookup after the
// create to a stream that is not there, which the server answers as such a member does; the
// lookup is taken again and gets the bucket. Without the wait, the open fails on that first
// answer. A real cluster cannot stand in here: its member catches up before the lookup asks, run
// after run.
func TestCreateMissingCopiedBucketWaitsForTheMemberToApplyItsCreate(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(SessionBucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })

	relay.Misdirect(1, 1, openSubject("envoy_not_applied_yet"))
	kv, err := CreateMissingCopiedBucket(t.Context(), conn, js, SessionBucket, 1)
	if err != nil {
		t.Fatalf("a create-only open whose member first answered its lookup after the create \"stream not found\" = %v, want the bucket opened once the member has it", err)
	}
	// Four reads ride the bucket's STREAM.INFO up to here: the lookup, the lookup after the create
	// answered "stream not found", that lookup again, which found the bucket, and the handle open.
	// The stream read below is a fifth.
	if sends := relay.Sent(); sends != 4 {
		t.Fatalf("reads of the bucket's stream sent = %d, want 4: the lookup, the lookup after the create answered as a member behind, that lookup again, and the handle open", sends)
	}
	if _, err := kv.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle: %v", err)
	}
}
