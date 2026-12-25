package bus

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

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

func sessionBucketConfig(replicas int) nats.KeyValueConfig {
	config, _ := CopiedBucketConfig(SessionBucket, replicas)
	return config
}

func TestCreateMissingCopiedBucketCreatesWhatCreateCopiedBucketCreates(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	streamOf := func(create func(context.Context, *nats.Conn, nats.JetStreamContext) (KeyValue, error)) (nats.StreamConfig, KeyValue) {
		_, uri := testnats.Start(t)
		conn, js := serverJetStream(t, uri)
		kv, err := create(t.Context(), conn, js)
		if err != nil {
			t.Fatalf("create %s: %v", SessionBucket, err)
		}
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		return info.Config, kv
	}
	want, _ := streamOf(func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) (KeyValue, error) {
		return CreateCopiedBucket(ctx, conn, js, SessionBucket, 1)
	})
	const stamp = "envoy.test.stamp"
	for name, create := range map[string]func(context.Context, *nats.Conn, nats.JetStreamContext, nats.KeyValueConfig, map[string]string) (KeyValue, error){
		"CreateMissingCopiedBucket": CreateMissingCopiedBucket,
		"RecreateCopiedBucket":      RecreateCopiedBucket,
	} {
		got, kv := streamOf(func(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) (KeyValue, error) {
			return create(ctx, conn, js, sessionBucketConfig(1), map[string]string{stamp: "stamped"})
		})
		if got.Metadata[stamp] != "stamped" {
			t.Fatalf("%s made %s with the metadata %v, want %s=stamped among it", name, stream, got.Metadata, stamp)
		}
		if _, stamped := want.Metadata[stamp]; stamped {
			t.Fatalf("CreateCopiedBucket made %s with %s, which only %s's caller gives", stream, stamp, name)
		}
		delete(got.Metadata, stamp)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s made %+v beside its metadata\nCreateCopiedBucket makes %+v", name, got, want)
		}
		if _, err := kv.Put("session-1", []byte("held")); err != nil {
			t.Fatalf("write a key through the handle: %v", err)
		}
		if entry, err := kv.Get("session-1"); err != nil || string(entry.Value()) != "held" {
			t.Fatalf("read the key back through the handle: %v, %v", entry, err)
		}
	}
}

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

	_, err = CreateMissingCopiedBucket(t.Context(), conn, js, sessionBucketConfig(3), nil)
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

// If this test fails because it is brittle, delete it.
func TestCreateMissingCopiedBucketRefusesABucketItsCreateFindsInUse(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	_, uri := testnats.Start(t)
	conn, js := serverJetStream(t, uri)
	config, _ := CopiedBucketConfig(SessionBucket, 1)
	config.History = 2
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket another client made: %v", err)
	}

	member := &behindMember{JetStreamContext: js}
	member.misses.Store(1)
	start := time.Now()
	kv, err := CreateMissingCopiedBucket(t.Context(), conn, member, sessionBucketConfig(1), nil)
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

type serverBefore211 struct{ *behindMember }

func (s serverBefore211) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	info, err := s.behindMember.StreamInfo(stream, opts...)
	if info != nil {
		info.Config.Metadata = nil
	}
	return info, err
}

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

	member := &behindMember{JetStreamContext: js}
	member.misses.Store(1)
	kv, err := CreateMissingCopiedBucket(t.Context(), conn, serverBefore211{member}, sessionBucketConfig(1), nil)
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
}

func TestAnUnansweredCreateOfAMissingCopiedBucketIsSentAgain(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), createSubject(SessionBucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })

	relay.Arm(1)
	opened := runCall(func() (KeyValue, error) {
		return CreateMissingCopiedBucket(t.Context(), conn, js, sessionBucketConfig(1), nil)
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

func TestAnUnansweredLookupOfAMissingCopiedBucketIsSentAgainOnTheClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(SessionBucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })

	relay.Arm(1)
	created := runCall(func() (KeyValue, error) {
		return CreateMissingCopiedBucket(t.Context(), conn, js, sessionBucketConfig(1), nil)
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it reads every goroutine of the process (goroutinetest.Running), and every other create of a bucket runs addBucketStream too.
func TestACreateMissingCopiedBucketCancelledWithItsAccountInfoInFlightSendsNoCreate(t *testing.T) {
	stream := "KV_" + SessionBucket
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
	open := func(ctx context.Context, release <-chan struct{}) <-chan error {
		relay.HoldNext(release)
		answer := make(chan error, 1)
		go func() {
			_, err := CreateMissingCopiedBucket(ctx, conn, js, sessionBucketConfig(1), nil)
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
}

const createInBus = "github.com/sjawhar/envoy/internal/bus.addBucketStream("

func TestCreateMissingCopiedBucketWaitsForTheMemberToApplyItsCreate(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), openSubject(SessionBucket))
	conn, js := relayedJetStream(t, relay, fake)
	t.Cleanup(func() { _ = js.DeleteKeyValue(SessionBucket) })

	relay.Misdirect(1, 1, openSubject("envoy_not_applied_yet"))
	kv, err := CreateMissingCopiedBucket(t.Context(), conn, js, sessionBucketConfig(1), nil)
	if err != nil {
		t.Fatalf("a create-only open whose member first answered its lookup after the create \"stream not found\" = %v, want the bucket opened once the member has it", err)
	}
	if sends := relay.Sent(); sends != 4 {
		t.Fatalf("reads of the bucket's stream sent = %d, want 4: the lookup, the lookup after the create answered as a member behind, that lookup again, and the handle open", sends)
	}
	if _, err := kv.ReadStreamState(context.Background()); err != nil {
		t.Fatalf("read the bucket's stream through the handle: %v", err)
	}
}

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
