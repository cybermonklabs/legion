package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func bucketMaxAge(t *testing.T, conn *natsgo.Conn) time.Duration {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(t), "KV_"+bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the CI bucket's stream: %v", err)
	}
	return stream.CachedInfo().Config.MaxAge
}

func verifyRequestStored(t *testing.T, kv bus.KeyValue, st State) time.Time {
	t.Helper()
	entry, err := kv.WatchHandle().Get(testnats.Context(t), verifyKey(st.Owner, st.Repo, st.Number, st.SHA))
	if err != nil {
		t.Fatalf("read the verify request of %s: %v", st.SHA, err)
	}
	return entry.Created()
}

func TestAListingForgetsARequestOlderThanTheBucketsMaxAge(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	st := writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), strings.Repeat("c", 40))
	requests := newVerifyWatch(t)
	kv := dispatchWriter(t, conn).store.kv()
	stored := verifyRequestStored(t, kv, st)
	now := stored
	requests.now = func() time.Time { return now }
	list := func() []contracts.CIVerifyRequest {
		t.Helper()
		listed, err := requests.list(testwait.Context(t), kv)
		if err != nil {
			t.Fatalf("list the requests: %v", err)
		}
		return listed
	}
	if listed := list(); len(listed) != 1 || listed[0].Head.SHA != st.SHA {
		t.Fatalf("the first listing answered %+v, want the request", listed)
	}

	maxAge := bucketMaxAge(t, conn)
	now = stored.Add(maxAge + time.Minute)
	if listed := list(); len(listed) != 0 {
		t.Fatalf("a listing past the bucket's MaxAge %v since the request was written answered %+v, want it forgotten", maxAge, listed)
	}
}

func TestAVerifyWatchRepairSurvivesItsListingDeadline(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	st := writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), strings.Repeat("e", 40))
	proxy := testnats.StartProxy(t, testnats.URL(t))
	relayed := reconnectingConn(t, proxy.URL())
	fake := clocktest.New(time.Now())
	writer := dispatchWriter(t, relayed, WithWriterClock(fake))
	writer.requests.now = fake.Now
	want, err := writer.VerifyRequests(testwait.Context(t))
	if err != nil || len(want) != 1 || want[0].Head.SHA != st.SHA {
		t.Fatalf("the listing before the reconnect answered %+v (%v), want the one request", want, err)
	}
	if err := relayed.ForceReconnect(); err != nil {
		t.Fatalf("drop the connection: %v", err)
	}
	testwait.Eventually(t, "the writer's reconnect", func() bool { return relayed.Stats().Reconnects > 0 && relayed.IsConnected() })

	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	creation := proxy.Withhold("", verifyRequestKeys)
	t.Cleanup(creation.Release)
	list := func() <-chan listAnswer {
		answered := make(chan listAnswer, 1)
		go func() {
			listed, err := writer.VerifyRequests(testwait.Context(t))
			answered <- listAnswer{listed: listed, err: err}
		}()
		return answered
	}
	first := list()
	testwait.Receive(t, "the repair's consumer creation", creation.Held())
	fake.Advance(RecordWait)
	if got := testwait.Receive(t, "the listing to finish at its own four-second deadline", first); !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("the listing over a held repair answered %+v (%v), want its deadline", got.listed, got.err)
	}
	second := list()
	creation.Release()
	got := testwait.Receive(t, "a later caller to share the repair that outlived the first caller", second)
	if got.err != nil || !slices.Equal(got.listed, want) {
		t.Fatalf("the later caller answered %+v (%v), want the repaired listing %+v without restarting its setup", got.listed, got.err, want)
	}
	var made int
	for _, create := range creates.Take(t) {
		if create.DeliverPolicy == "last_per_subject" && create.FilterSubject == "$KV."+bus.CIStateBucket+"."+verifyRequestKeys {
			made++
		}
	}
	if made != 1 {
		t.Fatalf("recovery across two callers made %d new verify watches, want one shared repair", made)
	}
}

func TestALookupOfAVerifyRequestAnswersTheWatchsCopyAsItIsNow(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	st := writeVerifyRequest(t, s, strings.Repeat("d", 40))
	head := st.head()
	writer := dispatchWriter(t, conn)
	lookup := func() (contracts.CIVerifyRequest, time.Time, bool) {
		t.Helper()
		request, written, held, err := writer.VerifyRequest(head)
		if err != nil {
			t.Fatalf("look up the head's request once the watch follows its bucket: %v", err)
		}
		return request, written, held
	}

	if request, _, held, err := writer.VerifyRequest(head); !errors.Is(err, errVerifyWatchDown) || held {
		t.Fatalf("the lookup before any listing answered %+v, held %v, error %v; want no request and %v", request, held, err, errVerifyWatchDown)
	}
	listed, err := writer.VerifyRequests(testwait.Context(t))
	if err != nil || len(listed) != 1 {
		t.Fatalf("the listing answered %+v (error %v), want the one request", listed, err)
	}
	request, written, held := lookup()
	if !held || request != listed[0] || written.IsZero() {
		t.Fatalf("the lookup after the listing answered %+v written at %v, held %v; want the request listed, %+v, at its write", request, written, held, listed[0])
	}

	rewritten, err := s.requestVerify(t.Context(), head, 2, "")
	if err != nil {
		t.Fatalf("write the request again: %v", err)
	}
	var rewrittenAt time.Time
	newest := testwait.Until(t, "a lookup of the request written again", func() (contracts.CIVerifyRequest, bool) {
		request, at, held := lookup()
		rewrittenAt = at
		return request, held && request.Revision == rewritten
	})
	if newest.Episode != 2 || newest.Stream != listed[0].Stream {
		t.Fatalf("the lookup of the request written again answered %+v, want episode 2 in the stream listed, %d", newest, listed[0].Stream)
	}
	if !rewrittenAt.After(written) {
		t.Fatalf("the lookup of the request written again answered its write at %v, want the later write, after the first at %v", rewrittenAt, written)
	}

	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	if err := s.kv().Delete(key); err != nil {
		t.Fatalf("delete the request: %v", err)
	}
	testwait.Until(t, "a lookup that holds no request once its delete has reached the watch", func() (contracts.CIVerifyRequest, bool) {
		request, _, held := lookup()
		return request, !held
	})

	if _, err := s.requestVerify(t.Context(), head, 3, ""); err != nil {
		t.Fatalf("write a request of a new episode: %v", err)
	}
	testwait.Until(t, "a lookup of the new episode's request", func() (contracts.CIVerifyRequest, bool) {
		request, _, held := lookup()
		return request, held && request.Episode == 3
	})
	stored := verifyRequestStored(t, writer.store.kv(), st)
	writer.requests.now = func() time.Time { return stored.Add(bucketMaxAge(t, conn) + time.Minute) }
	if request, _, held := lookup(); held {
		t.Fatalf("the lookup of a request the bucket stored longer ago than its MaxAge answered %+v, want none", request)
	}
}

type afterVerifyDelete struct {
	jetstream.KeyValue
	after func()
}

func (kv afterVerifyDelete) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := kv.KeyValue.Delete(ctx, key, opts...); err != nil {
		return err
	}
	kv.after()
	return nil
}

func TestDoneVerifyingKeepsAReplacementCopiedBeforeItsDeleteReturns(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openVerifyingStore(t, conn, verifyFake())
	revision, err := store.requestVerify(t.Context(), verifyHead, 1, "old-claim")
	if err != nil {
		t.Fatalf("write the old claim's request: %v", err)
	}
	writer := dispatchWriter(t, conn)
	old := listedRequest(t, writer, revision)
	base := writer.store.kv()
	var fresh contracts.CIVerifyRequest
	wrapped := afterVerifyDelete{KeyValue: base.WatchHandle(), after: func() {
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("bind JetStream: %v", err)
		}
		if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
			t.Fatalf("delete the old request's bucket after its delete committed: %v", err)
		}
		testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
			Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
		})
		kv, err := js.KeyValue(bus.CIStateBucket)
		if err != nil {
			t.Fatalf("bind the replacement bucket: %v", err)
		}
		for next := uint64(1); next < old.Revision; next++ {
			if _, err := kv.Put(fmt.Sprintf("pad.%d", next), []byte("{}")); err != nil {
				t.Fatalf("pad the replacement bucket before revision %d: %v", old.Revision, err)
			}
		}
		value, err := json.Marshal(verifyRequest{
			Kind: verifyKeyPrefix, Owner: verifyHead.Owner, Repo: verifyHead.Repo,
			Number: verifyHead.Number, SHA: verifyHead.SHA, Generation: old.Episode, ClaimID: "new-claim",
		})
		if err != nil {
			t.Fatalf("encode the new claim's request: %v", err)
		}
		repeated, err := kv.Put(verifyKey(verifyHead.Owner, verifyHead.Repo, verifyHead.Number, verifyHead.SHA), value)
		if err != nil || repeated != old.Revision {
			t.Fatalf("write the replacement request at revision %d: got %d (%v)", old.Revision, repeated, err)
		}
		if err := writer.requests.watcher.Rewatch(testwait.Context(t), conn); err != nil {
			t.Fatalf("refresh the process watch before the old delete returns: %v", err)
		}
		fresh = listedRequest(t, writer, repeated)
		if fresh.Stream == old.Stream || fresh.ClaimID == old.ClaimID || fresh.Revision != old.Revision {
			t.Fatalf("the replacement did not preserve only the numeric revision: old %+v, fresh %+v", old, fresh)
		}
	}}
	writer.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(base.Legacy(), wrapped, base.Streams())
	}

	if err := writer.DoneVerifying(t.Context(), old); err != nil {
		t.Fatalf("finish the old stream's committed request deletion: %v", err)
	}

	held, _, queued, err := writer.VerifyRequest(fresh.Head)
	if err != nil || !queued || held != fresh {
		t.Fatalf("the old deletion removed the new incarnation from the local watch: %+v, queued %v (%v), want %+v", held, queued, err, fresh)
	}
	entry, err := base.Get(verifyKey(fresh.Head.Owner, fresh.Head.Repo, fresh.Head.Number, fresh.Head.SHA))
	if err != nil || entry.Revision() != fresh.Revision {
		t.Fatalf("the replacement request no longer exists in storage: %v (%v), want revision %d", entry, err, fresh.Revision)
	}
	if requests, err := writer.VerifyRequests(testwait.Context(t)); err != nil || len(requests) != 1 || requests[0] != fresh {
		t.Fatalf("the replacement request is not queued for its own read: %+v (%v)", requests, err)
	}
}

type pausedVerifyRefill struct {
	verifyCache
	key        string
	applied    chan kvwatch.Read
	completing chan kvwatch.Read
	release    <-chan struct{}
}

func (c pausedVerifyRefill) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.verifyCache.Apply(entry, read)
	if read.Recreated && entry.Key == c.key && entry.Op == kvwatch.OpPut {
		c.applied <- read
	}
}

func (c pausedVerifyRefill) CompleteRead(read kvwatch.Read) {
	if read.Recreated {
		c.completing <- read
		<-c.release
	}
	c.verifyCache.CompleteRead(read)
}

func TestDoneVerifyingKeepsTheSameClaimRestoredBeforeRefillCompletes(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openVerifyingStore(t, conn, verifyFake())
	revision, err := store.requestVerify(t.Context(), verifyHead, 1, "surviving-claim")
	if err != nil {
		t.Fatalf("write the surviving claim's request: %v", err)
	}
	writer := dispatchWriter(t, conn)
	base := writer.store.kv()
	key := verifyKey(verifyHead.Owner, verifyHead.Repo, verifyHead.Number, verifyHead.SHA)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	paused := pausedVerifyRefill{
		verifyCache: verifyCache{writer.requests}, key: key,
		applied: make(chan kvwatch.Read, 1), completing: make(chan kvwatch.Read, 1), release: release,
	}
	waits := &fakeWaits{}
	options := append([]kvwatch.Option{
		kvwatch.WithKeys(verifyRequestKeys),
		kvwatch.WithRereadBackoff(verifyRereads),
		kvwatch.WithStaleBound(verifyStaleBound),
		kvwatch.WithLogger(writer.requests.logger.Slog()),
		kvwatch.WithStreamProbeInterval(0),
	}, waits.options()...)
	writer.requests.watcher = kvwatch.New("ci verify requests", base, paused, options...)
	writer.requests.life = lifeOf(conn)
	writer.requests.watcher.Start()
	old := listedRequest(t, writer, revision)
	asked, err := base.Get(key)
	if err != nil {
		t.Fatalf("read the surviving claim's stored request: %v", err)
	}
	fresh := old
	wrapped := afterVerifyDelete{KeyValue: base.WatchHandle(), after: func() {
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("bind JetStream: %v", err)
		}
		if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
			t.Fatalf("delete stream A after its request deletion committed: %v", err)
		}
		testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
			Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
		})
		kv, err := js.KeyValue(bus.CIStateBucket)
		if err != nil {
			t.Fatalf("bind stream B: %v", err)
		}
		for next := uint64(1); next < old.Revision; next++ {
			if _, err := kv.Put(fmt.Sprintf("pad.%d", next), []byte("{}")); err != nil {
				t.Fatalf("pad stream B before revision %d: %v", old.Revision, err)
			}
		}
		repeated, err := kv.Put(key, asked.Value())
		if err != nil || repeated != old.Revision {
			t.Fatalf("restore the same claim at revision %d: got %d (%v)", old.Revision, repeated, err)
		}
		if err := writer.requests.watcher.Rewatch(testwait.Context(t), conn); err != nil {
			t.Fatalf("start stream B's refill before stream A's delete returns: %v", err)
		}
		applied := testwait.Receive(t, "stream B's restored request to reach the production copy", paused.applied)
		completing := testwait.Receive(t, "stream B's refill to pause before CompleteRead", paused.completing)
		if applied != completing || !applied.Recreated || applied.Stream.UnixNano() == old.Stream {
			t.Fatalf("the paused refill did not apply the replacement stream: applied %+v, completing %+v, stream A %d", applied, completing, old.Stream)
		}
		fresh.Stream = applied.Stream.UnixNano()
		if writer.requests.watcher.Following() {
			t.Fatal("stream B's paused refill already follows its bucket")
		}
		writer.requests.mu.Lock()
		copied, kept := writer.requests.requests.Get(key)
		writer.requests.mu.Unlock()
		if !kept || copied.request.Head != old.Head || copied.request.Revision != old.Revision ||
			copied.request.Episode != old.Episode || copied.request.ClaimID != old.ClaimID {
			t.Fatalf("the refill did not copy the surviving request before stream A's delete returned: %+v, kept %v", copied, kept)
		}
	}}
	writer.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(base.Legacy(), wrapped, base.Streams())
	}

	if err := writer.DoneVerifying(t.Context(), old); err != nil {
		t.Fatalf("finish stream A's successful delete while stream B's refill is paused: %v", err)
	}
	resume()
	if err := writer.requests.watcher.WaitFollowing(testwait.Context(t)); err != nil {
		t.Fatalf("finish stream B's refill after stream A's local drop: %v", err)
	}

	held, written, queued, err := writer.VerifyRequest(fresh.Head)
	if err != nil || !queued || held != fresh || written.IsZero() {
		t.Errorf("stream A's completed delete evicted stream B's restored request: %+v written %v, queued %v (%v), want %+v", held, written, queued, err, fresh)
	}
	entry, err := base.Get(key)
	if err != nil || entry.Revision() != fresh.Revision || string(entry.Value()) != string(asked.Value()) {
		t.Fatalf("stream B no longer stores the surviving request: %v (%v), want revision %d and the original value", entry, err, fresh.Revision)
	}
	if requests, err := writer.VerifyRequests(testwait.Context(t)); err != nil || len(requests) != 1 || requests[0] != fresh {
		t.Fatalf("the completed watch lost stream B's restored request: %+v (%v), want %+v", requests, err, fresh)
	}

	writer.store.kv = func() bus.KeyValue { return base }
	if err := writer.DoneVerifying(t.Context(), fresh); err != nil {
		t.Fatalf("delete stream B's matching request after its refill completed: %v", err)
	}
	if held, _, queued, err := writer.VerifyRequest(fresh.Head); err != nil || queued {
		t.Fatalf("matching cleanup kept stream B's completed request locally: %+v, queued %v (%v)", held, queued, err)
	}
	if requests, err := writer.VerifyRequests(testwait.Context(t)); err != nil || len(requests) != 0 {
		t.Fatalf("matching cleanup left a completed request listed: %+v (%v)", requests, err)
	}
	if _, err := base.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("matching cleanup left stream B's request in storage: %v", err)
	}
}
