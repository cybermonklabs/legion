package cistore

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(t), "KV_"+bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the CI bucket's stream: %v", err)
	}
	maxAge := stream.CachedInfo().Config.MaxAge
	now = stored.Add(maxAge + time.Minute)
	if listed := list(); len(listed) != 0 {
		t.Fatalf("a listing past the bucket's MaxAge %v since the request was written answered %+v, want it forgotten", maxAge, listed)
	}
}
