package cistore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeVerifyRequest writes a verify request of the head sha through s, as the listener's summary
// loop does (Store.requestVerify), and answers the state it names.
func writeVerifyRequest(t *testing.T, s *Store, sha string) State {
	t.Helper()
	st := State{Owner: "listing", Repo: "waits", Number: "1", SHA: sha}
	if _, err := s.requestVerify(t.Context(), st, 1); err != nil {
		t.Fatalf("write a verify request: %v", err)
	}
	return st
}

// A listing right after a repair waits, within its bound, for the read the repair began, and
// answers the requests once that read follows the bucket, rather than at once with an error: every
// pass whose listing fails logs a WARN and waits a whole pass, while the repair's read follows the
// bucket within seconds.
func TestAListingRightAfterARepairWaitsForItsRead(t *testing.T) {
	url := testnats.URL(t)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	st := writeVerifyRequest(t, openVerifyingStore(t, conn), strings.Repeat("b", 40))
	requests := NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	first := testnats.Connect(t, url)
	t.Cleanup(first.Close)
	if _, err := requests.list(ctx, dispatchWriter(t, first).store.kv()); err != nil {
		t.Fatalf("the first listing: %v", err)
	}
	first.Close()
	testwait.Until(t, "the watcher on the closed connection to end", func() (error, bool) {
		err := requests.watcher.Err()
		return err, err != nil
	})

	second := testnats.Connect(t, url)
	t.Cleanup(second.Close)
	listed, err := requests.list(ctx, dispatchWriter(t, second).store.kv())
	if err != nil {
		t.Fatalf("the listing that made the ended watch again answered %v; want it to wait for the read it began and list the request", err)
	}
	if len(listed) != 1 || listed[0].Head.SHA != st.SHA {
		t.Fatalf("the listing that made the ended watch again answered %+v, want the one request the bucket holds", listed)
	}
}

// A request the bucket stored longer ago than its stream's MaxAge has expired with no delete
// marker, so no record of the watch takes it out of the copy: a listing forgets it rather than
// answer it again at every pass until a read of the whole set.
func TestAListingForgetsARequestOlderThanTheBucketsMaxAge(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	st := writeVerifyRequest(t, openVerifyingStore(t, conn), strings.Repeat("c", 40))
	requests := NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	now := time.Now()
	requests.now = func() time.Time { return now }
	kv := dispatchWriter(t, conn).store.kv()
	list := func() []contracts.CIVerifyRequest {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		listed, err := requests.list(ctx, kv)
		if err != nil {
			t.Fatalf("list the requests: %v", err)
		}
		return listed
	}
	if listed := list(); len(listed) != 1 || listed[0].Head.SHA != st.SHA {
		t.Fatalf("the first listing answered %+v, want the request", listed)
	}

	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the CI bucket's stream: %v", err)
	}
	now = now.Add(info.Config.MaxAge + time.Minute)
	if listed := list(); len(listed) != 0 {
		t.Fatalf("a listing past the bucket's MaxAge %v since the request was written answered %+v, want it forgotten", info.Config.MaxAge, listed)
	}
}
