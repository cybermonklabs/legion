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

// The operator opens a raw connection, so these controls must not depend on a bus client owning it.
func serverJetStream(t *testing.T, uri string) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, uri, nats.FlusherTimeout(UntilGiveUp(t)))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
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
		fake := clocktest.New(time.Now())
		ctx := WithoutRealClockBound(withWaitClock(testnats.Context(t), fake))
		kv, err := create(ctx, conn, js, SessionBucket, 1)
		if err != nil {
			t.Fatalf("create %s: %v", SessionBucket, err)
		}
		info, err := js.StreamInfo(stream, nats.Context(ctx))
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
	fake := clocktest.New(time.Now())
	ctx := WithoutRealClockBound(withWaitClock(testnats.Context(t), fake))
	config, _ := CopiedBucketConfig(SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket at one copy: %v", err)
	}
	before, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	writes := testnats.WatchStreamWrites(t, uri, "DELETE", "PURGE")

	_, err = CreateMissingCopiedBucket(ctx, conn, js, SessionBucket, 3)
	if !errors.Is(err, ErrBucketExists) || !strings.Contains(err.Error(), stream+" STREAM.INFO") {
		t.Fatalf("a create-only open of a bucket its lookup finds = %v, want ErrBucketExists named for the lookup", err)
	}
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the create-only open wrote %v", got)
	}
	after, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil || after.Config.Replicas != 1 || !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) {
		t.Fatalf("the bucket after the create-only open: %v, %+v; want it as it was, %+v", err, after, before)
	}

	if _, err := CreateCopiedBucket(ctx, conn, js, SessionBucket, 3); err != nil {
		t.Fatalf("control: CreateCopiedBucket of the bucket at three copies: %v", err)
	}
	if got := writes.Take(t); len(got) != 1 || got[0] != "$JS.API.STREAM.UPDATE."+stream {
		t.Fatalf("control: CreateCopiedBucket wrote %v, want the update that raises the copies", got)
	}
	if raised, err := js.StreamInfo(stream, nats.Context(ctx)); err != nil || raised.Config.Replicas != 3 {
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
// The caller's clock stays stationary, with no real-clock send bound, so waiting for an unanswered
// period, a read limit or the start's guard cannot satisfy the shared wait for the refusal.
func TestCreateMissingCopiedBucketRefusesABucketItsCreateFindsInUse(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	_, uri := testnats.Start(t)
	fake := clocktest.New(time.Now())
	conn, js := serverJetStream(t, uri)
	ctx, cancel := context.WithCancel(WithoutRealClockBound(withWaitClock(testnats.Context(t), fake)))
	defer cancel()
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
	refused := runCall(func() (KeyValue, error) {
		return CreateMissingCopiedBucket(ctx, conn, member, SessionBucket, 1)
	})
	defer func() {
		cancel()
		<-refused.done
	}()
	kv, err := refused.await(t, "the create-only open to return the create refusal without its clock moving")
	if err := ctx.Err(); err != nil {
		t.Fatalf("the create-only open waited until its caller ended: %v", err)
	}
	if !errors.Is(err, ErrBucketExists) || !errors.Is(err, nats.ErrStreamNameAlreadyInUse) || !strings.Contains(err.Error(), stream+" create") || kv.Opened() {
		t.Fatalf("a create-only open whose create is answered \"already in use\" = %v (handle opened: %t), want ErrBucketExists named for the create and no handle", err, kv.Opened())
	}
	if creates := member.answeredCreates(); len(creates) != 1 || !errors.Is(creates[0], nats.ErrStreamNameAlreadyInUse) {
		t.Fatalf("the create-only open's creates were answered %v, want one answered %v", creates, nats.ErrStreamNameAlreadyInUse)
	}
	if left := member.misses.Load(); left != 0 {
		t.Fatalf("the member was behind for %d reads the create-only open never made, so this row holds nothing", left)
	}

	// The lookup, the create's read of the stream and the lookup after the create.
	control := &behindMember{JetStreamContext: js}
	control.misses.Store(3)
	kv, err = CreateCopiedBucket(ctx, conn, control, SessionBucket, 1)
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
// the bucket's stream.
func TestAnUnansweredCreateOfAMissingCopiedBucketIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), createSubject(SessionBucket))
	client, err := ConnectLettingRetries(t, Connect, []string{relay.URL()}, answered(t,
		WithClock(fake),
		WithWriteDeadline(UntilGiveUp(t)),
	)...)
	if err != nil {
		t.Fatalf("connect the create-only opener through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn, js := client.Conn, client.JS()
	caller := testnats.Context(t)
	t.Cleanup(func() { _ = js.DeleteStream("KV_"+SessionBucket, nats.Context(caller)) })
	ctx, cancel := context.WithCancel(WithoutRealClockBound(withWaitClock(caller, fake)))
	defer cancel()

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return CreateMissingCopiedBucket(ctx, conn, js, SessionBucket, 1)
	})
	defer func() {
		cancel()
		<-opened.done
	}()
	awaitSent(t, relay, 1, "the create-only open's first create, which the relay drops")
	moveTo(t, fake, start.Add(RequestTimeout), "the lost create's wait")
	kv, err := opened.await(t, "the create-only open to go on once the lost create's wait passed")
	if err != nil {
		t.Fatalf("a create-only open whose first create drew no answer = %v, want the bucket created", err)
	}
	if _, err := kv.ReadStreamState(caller); err != nil {
		t.Fatalf("read the bucket's stream through the handle: %v", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want 2: the lost one and the one that made the bucket", sends)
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
	client, err := ConnectLettingRetries(t, Connect, []string{relay.URL()}, answered(t,
		WithClock(fake),
		WithWriteDeadline(UntilGiveUp(t)),
	)...)
	if err != nil {
		t.Fatalf("connect the create-only opener through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn, js := client.Conn, client.JS()
	caller := testnats.Context(t)
	t.Cleanup(func() { _ = js.DeleteStream("KV_"+SessionBucket, nats.Context(caller)) })
	ctx := WithoutRealClockBound(withWaitClock(caller, fake))

	relay.Misdirect(1, 1, openSubject("envoy_not_applied_yet"))
	kv, err := CreateMissingCopiedBucket(ctx, conn, js, SessionBucket, 1)
	if err != nil {
		t.Fatalf("a create-only open whose member first answered its lookup after the create \"stream not found\" = %v, want the bucket opened once the member has it", err)
	}
	// Four reads ride the bucket's STREAM.INFO up to here: the lookup, the lookup after the create
	// answered "stream not found", that lookup again, which found the bucket, and the handle open.
	// The stream read below is a fifth.
	if sends := relay.Sent(); sends != 4 {
		t.Fatalf("reads of the bucket's stream sent = %d, want 4: the lookup, the lookup after the create answered as a member behind, that lookup again, and the handle open", sends)
	}
	if _, err := kv.ReadStreamState(caller); err != nil {
		t.Fatalf("read the bucket's stream through the handle: %v", err)
	}
}
