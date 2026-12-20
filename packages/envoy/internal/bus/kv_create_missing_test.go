package bus

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
// for that bucket nor opens it, and reads the stream no further (addBucketStream). The member here
// answers the lookup as one that has not applied the other client's create does, and sends the
// create to the server, which answers it as the cluster does (behindMember). The control is
// CreateCopiedBucket with the same member, which waits the member out and opens the bucket. A
// member whose misses were not all taken would hold nothing: the open never met the member behind.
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

	// The lookup.
	member := &behindMember{JetStreamContext: js}
	member.misses.Store(1)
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

// serverBefore211 answers each read of a stream (StreamInfo) as a nats-server before 2.11 does,
// with the stream's configuration and no metadata of the server's own (_nats.ver, _nats.level,
// _nats.req.level), and passes every other request to its member.
type serverBefore211 struct{ *behindMember }

func (s serverBefore211) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := s.behindMember.StreamInfo(stream, opts...)
	if info != nil {
		info.Config.Metadata = nil
	}
	return info, err
}

// A create-only open updates no stream its create finds in use, whatever configuration the server
// reports for it. Another client made the session bucket, between the open's lookup (which the
// member misses, behindMember) and its create, with the discard policy and direct get of a KV made
// before nats-server 2.7.2 and 2.9, and the server answers each read of the stream with no metadata
// of its own, as one before 2.11 does (serverBefore211). The open answers ErrBucketExists named for
// the create, sends the stream its create alone and leaves the bucket as the other client made it.
// The control is the normal path's step on the same answers (createBucketStream), which reads the
// stream, finds it equal to its own but for those two settings, and updates it. On nats-server
// 2.15.1's own answers, which carry that metadata, the normal path sends no update either.
func TestCreateMissingCopiedBucketUpdatesNoStreamItsCreateFindsInUse(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	_, uri := testnats.Start(t)
	conn, js := serverJetStream(t, uri)
	config, _ := CopiedBucketConfig(SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket another client made: %v", err)
	}
	made, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	legacy := made.Config
	legacy.Discard, legacy.AllowDirect = nats.DiscardOld, false
	if _, err := js.UpdateStream(&legacy); err != nil {
		t.Fatalf("give the bucket an old discard policy and no direct get: %v", err)
	}
	before, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	writes := testnats.WatchStreamWrites(t, uri)

	// The lookup.
	member := &behindMember{JetStreamContext: js}
	member.misses.Store(1)
	kv, err := CreateMissingCopiedBucket(t.Context(), conn, serverBefore211{member}, SessionBucket, 1)
	if !errors.Is(err, ErrBucketExists) || !errors.Is(err, nats.ErrStreamNameAlreadyInUse) || !strings.Contains(err.Error(), stream+" create") || kv.Opened() {
		t.Fatalf("a create-only open whose create finds the stream in use, on a server answering no metadata = %v (handle opened: %t), want ErrBucketExists named for the create and no handle", err, kv.Opened())
	}
	if got := writes.Take(t); len(got) != 1 || got[0] != "$JS.API.STREAM.CREATE."+stream {
		t.Fatalf("the create-only open sent %v, want its create alone", got)
	}
	after, err := js.StreamInfo(stream)
	if err != nil || !reflect.DeepEqual(after.Config, before.Config) {
		t.Fatalf("the bucket after the create-only open: %v, %+v; want it as the other client made it, %+v", err, after, before)
	}
	if left := member.misses.Load(); left != 0 {
		t.Fatalf("the member was behind for %d reads the create-only open never made, so this row holds nothing", left)
	}

	// The control: the normal path's step on the same answers updates the stream.
	control := serverBefore211{&behindMember{JetStreamContext: js}}
	if _, err := createBucketStream(t.Context(), conn, control, &config); err != nil {
		t.Fatalf("control: the normal path's create on a server answering no metadata = %v, want the stream updated", err)
	}
	if got := writes.Take(t); len(got) != 2 || got[1] != "$JS.API.STREAM.UPDATE."+stream {
		t.Fatalf("control: the normal path's create sent %v, want its create and the update", got)
	}
	if updated, err := js.StreamInfo(stream); err != nil || updated.Config.Discard != nats.DiscardNew || !updated.Config.AllowDirect {
		t.Fatalf("control: the bucket after the normal path's create: %v, %+v; want discard new and direct get", err, updated)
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

// A create-only open must not say another client created the bucket when its own first create
// landed but a member answered 10008. The relay redirects that create to a responder which sends
// the original request to the cluster, waits for it to create the stream, and answers 10008.
// The next create finds that stream and the error must say this call may have made it.
func TestCreateMissingCopiedBucketMarksCreateAnsweredNoLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	subject := createSubject(SessionBucket)
	relay := testnats.StartUnansweredRelayOn(t, cluster.Servers[0].URL(), subject)
	conn := testnats.Connect(t, relay.URL())
	t.Cleanup(conn.Close)
	js, err := jetStreamOn(conn, RequestTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })
	responder := testnats.Connect(t, cluster.URL())
	t.Cleanup(responder.Close)
	const redirected = "test.create-answered-no-leader"
	first := make(chan error, 1)
	ctx := testnats.Context(t)
	sub, err := responder.Subscribe(redirected, func(msg *nats.Msg) {
		answer, requestErr := responder.RequestWithContext(ctx, subject, msg.Data)
		if requestErr == nil {
			var result struct {
				DidCreate bool `json:"did_create"`
			}
			requestErr = json.Unmarshal(answer.Data, &result)
			if requestErr == nil && !result.DidCreate {
				requestErr = errors.New("the first create did not confirm creation")
			}
		}
		first <- requestErr
		_ = msg.Respond(clusterNotAvailable("create"))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	relay.Misdirect(0, 1, redirected)
	_, err = CreateMissingCopiedBucket(ctx, conn, js, SessionBucket, 3)
	if firstErr := testwait.Receive(t, "the first create to land before the 10008 answer", first); firstErr != nil {
		t.Fatalf("control: first create: %v", firstErr)
	}
	if !errors.Is(err, ErrBucketExists) || !errors.Is(err, ErrStreamCreateSent) {
		t.Fatalf("create after 10008 = %v, want ErrBucketExists marked ErrStreamCreateSent", err)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Fatalf("creates sent = %d, want the redirected create and the retry", sends)
	}
}

// A create-only open whose context ends while its account info is in flight sends no create once
// that request is answered. The relay holds the open's $JS.API.INFO, the first request of its
// create, and the context is cancelled: the open answers at once (Bounded), leaving its create
// running on a goroutine of its own. The held request is then written to the server, which answers
// it, and that create reads its context before the STREAM.CREATE (addBucketStream) and sends none,
// so the server sees no create and holds no bucket. The test waits for that goroutine to end
// (createGoroutines), not a fixed time, before it reads what the create sent: with the read
// replaced by a 3 s sleep, the STREAM.CREATE goes out once the sleep ends and the test sees it.
// Before the release it checks that a goroutine of the open runs addBucketStream, so the wait is
// not a wait for nothing. The test is not parallel: while it runs, every test that calls t.Parallel
// is paused. The control is the same hold released with the context live: the create goes on and
// makes the bucket.
func TestACreateMissingCopiedBucketCancelledWithItsAccountInfoInFlightSendsNoCreate(t *testing.T) {
	// Not parallel: it reads every goroutine of the process (goroutinetest.Running), and every other
	// create of a bucket runs addBucketStream too.
	stream := "KV_" + SessionBucket
	// A server of the test's own, so no other test's account info rides the relay's subject.
	_, uri := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, accountInfoSubject())
	conn, js := relayedJetStream(t, relay, clocktest.New(time.Now()))
	writes := testnats.WatchStreamWrites(t, uri)
	watch := testnats.Connect(t, uri)
	t.Cleanup(watch.Close)
	infos, err := watch.SubscribeSync(accountInfoSubject())
	if err == nil {
		err = watch.Flush()
	}
	if err != nil {
		t.Fatalf("watch the account infos the server receives: %v", err)
	}
	// open starts the create-only open with the account info held, and returns once the relay
	// holds it.
	open := func(ctx context.Context, release <-chan struct{}) <-chan error {
		relay.HoldNext(release)
		answer := make(chan error, 1)
		go func() {
			_, err := CreateMissingCopiedBucket(ctx, conn, js, SessionBucket, 1)
			answer <- err
		}()
		for deadline := time.Now().Add(30 * time.Second); relay.Sent() == 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the open sent no account info in 30 s")
			}
		}
		return answer
	}

	before := goroutinetest.Running(createInBus)
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	answer := open(ctx, release)
	// The create the open leaves running once its context ends: each goroutine running the create
	// step now that did not before the open. Goroutine ids are never reused.
	var ours []uint64
	for _, id := range goroutinetest.Running(createInBus) {
		if !slices.Contains(before, id) {
			ours = append(ours, id)
		}
	}
	if len(ours) == 0 {
		close(release)
		t.Fatalf("no goroutine of the open runs addBucketStream while its account info is held, so the wait for the create to end would wait for nothing")
	}
	cancel()
	select {
	case err := <-answer:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the open whose context ended with its account info held = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatalf("the open had not answered 5 s after its context ended, with its account info held")
	}
	close(release)
	if _, err := infos.NextMsg(30 * time.Second); err != nil {
		t.Fatalf("the held account info did not reach the server in 30 s after its release: %v", err)
	}
	for deadline := time.Now().Add(30 * time.Second); slices.ContainsFunc(ours, goroutinetest.Live); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the create the open left running (goroutines %v) still ran 30 s after its held account info was released", ours)
		}
	}
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the open whose context ended sent %v after its held account info was answered, want no create", got)
	}
	if _, err := js.StreamInfo(stream); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("%s after the cancelled open: %v, want it absent", stream, err)
	}

	release = make(chan struct{})
	answer = open(t.Context(), release)
	close(release)
	if err := <-answer; err != nil {
		t.Fatalf("control: the open whose held account info was released with its context live = %v, want the bucket made", err)
	}
	if got := writes.Take(t); len(got) != 1 || got[0] != "$JS.API.STREAM.CREATE."+stream {
		t.Fatalf("control: the open sent %v, want its create alone", got)
	}
}

// createInBus is a bucket's create step, addBucketStream, as a goroutine's trace names it.
const createInBus = "github.com/sjawhar/envoy/internal/bus.addBucketStream("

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

// Every bucket a listener copies has the stream its create makes (CopiedBucketStreamConfig), at
// any copies and on any server version, and a bucket no listener copies has none.
func TestEveryCopiedBucketHasAStreamConfig(t *testing.T) {
	t.Parallel()
	for _, bucket := range CopiedBuckets() {
		for _, version := range []string{"2.6.2", "2.15.1"} {
			stream, ok := CopiedBucketStreamConfig(bucket, 3, version)
			if !ok || stream.Name != "KV_"+bucket || stream.Replicas != 3 {
				t.Errorf("CopiedBucketStreamConfig(%s, 3, %s) = %+v, %t; want the bucket's stream at three copies", bucket, version, stream, ok)
			}
		}
	}
	if stream, ok := CopiedBucketStreamConfig("envoy_not_copied", 1, "2.15.1"); ok {
		t.Errorf("CopiedBucketStreamConfig of a bucket no listener copies = %+v, want none", stream)
	}
}

// A STREAM.INFO answer's configuration is read with every field the server answers
// (ServedStreamConfig): fields newer than nats.go's legacy configuration, persist_mode and
// allow_atomic, are held, and a field jetstream.StreamConfig does not hold, as a server newer than
// this build's nats.go can answer, fails the read naming it rather than being dropped. A stream the
// server does not hold is nats.ErrStreamNotFound, as nats.go's StreamInfo names it, and any other
// refusal is the server's *nats.APIError.
func TestAServedStreamConfigHoldsEveryFieldTheServerAnswers(t *testing.T) {
	t.Parallel()
	config, err := servedStreamConfig([]byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"KV_x","persist_mode":"async","allow_atomic":true}}`))
	if err != nil || config.PersistMode != jetstream.AsyncPersistMode || !config.AllowAtomicPublish {
		t.Errorf("a configuration with persist_mode async and allow_atomic = %+v, %v; want both held", config, err)
	}
	if config, err := servedStreamConfig([]byte(`{"config":{"name":"KV_x","allow_later":true}}`)); err == nil || !strings.Contains(err.Error(), `unknown field "allow_later"`) {
		t.Errorf("a configuration with a field jetstream.StreamConfig does not hold = %+v, %v; want a failure naming allow_later", config, err)
	}
	if _, err := servedStreamConfig([]byte(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`)); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Errorf("the answer for a stream the server does not hold = %v, want nats.ErrStreamNotFound", err)
	}
	var refusal *nats.APIError
	if _, err := servedStreamConfig([]byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)); !errors.As(err, &refusal) || refusal.ErrorCode != 10008 {
		t.Errorf("the answer of another refusal = %v, want the server's *nats.APIError", err)
	}
}
