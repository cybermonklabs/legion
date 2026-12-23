package cistore

import (
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// bucketMaxAge is the MaxAge of the CI bucket's stream, past which a listing forgets a request.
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

// verifyRequestStored is when the bucket stored the verify request of st's head, on the server's
// clock: the time a listing reads the request's age against (verifyEntry.created). It reads through
// kv's jetstream handle, whose Get takes the test's deadline (testnats.Context).
func verifyRequestStored(t *testing.T, kv bus.KeyValue, st State) time.Time {
	t.Helper()
	entry, err := kv.WatchHandle().Get(testnats.Context(t), verifyKey(st.Owner, st.Repo, st.Number, st.SHA))
	if err != nil {
		t.Fatalf("read the verify request of %s: %v", st.SHA, err)
	}
	return entry.Created()
}

// A request the bucket stored longer ago than its stream's MaxAge has expired with no delete
// marker, so no record of the watch takes it out of the copy: a listing forgets it rather than
// answer it again at every pass until a read of the whole set.
func TestAListingForgetsARequestOlderThanTheBucketsMaxAge(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	st := writeVerifyRequest(t, openVerifyingStore(t, conn, verifyFake()), strings.Repeat("c", 40))
	requests := newVerifyWatch(t)
	kv := dispatchWriter(t, conn).store.kv()
	// The listing's clock starts at the moment the bucket stored the request.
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

// A writer's lookup of one head's verify request answers it from the process's watch of the
// requests as the watch holds it now, with no wait and no NATS call of its own: an error, and no
// request, before any listing has made the watch; once one has, the head's newest request the
// watch has had delivered, with its episode and the identity of its stream, a request written
// again since the listing included; no request once the delete of it has reached the watch; and
// none for a request the bucket stored longer ago than its MaxAge, which a listing forgets.
func TestALookupOfAVerifyRequestAnswersTheWatchsCopyAsItIsNow(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	st := writeVerifyRequest(t, s, strings.Repeat("d", 40))
	head := st.head()
	writer := dispatchWriter(t, conn)
	lookup := func() (contracts.CIVerifyRequest, bool) {
		t.Helper()
		request, held, err := writer.VerifyRequest(head)
		if err != nil {
			t.Fatalf("look up the head's request once the watch follows its bucket: %v", err)
		}
		return request, held
	}

	if request, held, err := writer.VerifyRequest(head); !errors.Is(err, errVerifyWatchDown) || held {
		t.Fatalf("the lookup before any listing answered %+v, held %v, error %v; want no request and %v", request, held, err, errVerifyWatchDown)
	}
	listed, err := writer.VerifyRequests(testwait.Context(t))
	if err != nil || len(listed) != 1 {
		t.Fatalf("the listing answered %+v (error %v), want the one request", listed, err)
	}
	if request, held := lookup(); !held || request != listed[0] {
		t.Fatalf("the lookup after the listing answered %+v, held %v; want the request listed, %+v", request, held, listed[0])
	}

	rewritten, err := s.requestVerify(t.Context(), head, 2, "")
	if err != nil {
		t.Fatalf("write the request again: %v", err)
	}
	newest := testwait.Until(t, "a lookup of the request written again", func() (contracts.CIVerifyRequest, bool) {
		request, held := lookup()
		return request, held && request.Revision == rewritten
	})
	if newest.Episode != 2 || newest.Stream != listed[0].Stream {
		t.Fatalf("the lookup of the request written again answered %+v, want episode 2 in the stream listed, %d", newest, listed[0].Stream)
	}

	key := verifyKey(head.Owner, head.Repo, head.Number, head.SHA)
	if err := s.kv().Delete(key); err != nil {
		t.Fatalf("delete the request: %v", err)
	}
	testwait.Until(t, "a lookup that holds no request once its delete has reached the watch", func() (contracts.CIVerifyRequest, bool) {
		request, held := lookup()
		return request, !held
	})

	if _, err := s.requestVerify(t.Context(), head, 3, ""); err != nil {
		t.Fatalf("write a request of a new episode: %v", err)
	}
	testwait.Until(t, "a lookup of the new episode's request", func() (contracts.CIVerifyRequest, bool) {
		request, held := lookup()
		return request, held && request.Episode == 3
	})
	stored := verifyRequestStored(t, writer.store.kv(), st)
	writer.requests.now = func() time.Time { return stored.Add(bucketMaxAge(t, conn) + time.Minute) }
	if request, held := lookup(); held {
		t.Fatalf("the lookup of a request the bucket stored longer ago than its MaxAge answered %+v, want none", request)
	}
}
