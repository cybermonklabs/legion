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
