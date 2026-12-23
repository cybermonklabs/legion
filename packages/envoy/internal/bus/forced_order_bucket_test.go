//go:build odatrace

package bus

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const forcedMetaParked = 10 * time.Second

// The first read of a selection bucket a rig made waits until the meta leader has applied the
// bucket (forcedRig.makeSelection). Held here, on R3, with the rig's connection on the meta leader:
// the meta leader's meta layer is parked at a consumer assignment of the notification stream, so it
// applies nothing after it, the bucket's assignment among them, while the other two members apply
// it, elect the bucket's leader and answer the create and the sentinel's write; the meta leader's
// answer to the create's own read is held, so the create takes the bucket leader's. Until the meta
// leader applies the bucket it answers any request for it "stream not found" (10059), and the other
// members' API workers are held at the first message get of the bucket after the rig is made, so
// that answer is the only one the first registration's read can take. The meta leader is released
// forcedMetaParked after the sentinel's write is applied, and the API workers once it is.
// TestForcedOrderLongSessionIDsAreKeptApartAndRefusedAsToday's R3 topology failed so once at a load
// of 702 to 862: "a 253-byte id: consumer names: the selection store is missing:
// KV_envoy_session_consumers (... err_code=10059 stream not found)". The control in the row: the
// meta leader still led the meta group, with its meta layer parked, when the sentinel's write was
// applied.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in startForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the meta leader and the API workers at that hook's hold points (Hooks.Hold at MetaApply, StreamApply and APIWorker).
func TestForcedOrderASelectionBucketIsReadOnlyOnceTheMetaLeaderHasAppliedIt(t *testing.T) {
	skipOnARefusedServer(t)
	r := startForcedRig(t, forcedorder.Topologies[2])
	leader := r.Cluster.MetaLeader()
	if leader < 0 {
		t.Fatal("no member of the ready cluster leads its meta group")
	}
	r.conn = testnats.Connect(t, r.Servers.Servers[leader].URL())
	t.Cleanup(r.conn.Close)
	const parked = "forced-meta-parked"
	meta := r.Hooks.Hold(testnats.MetaApply, testnats.OnServer(r.Servers.Servers[leader]), testnats.Stream(Stream), testnats.Consumer(parked))
	js, err := r.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = js.AddConsumer(Stream, &natsgo.ConsumerConfig{Durable: parked, AckPolicy: natsgo.AckExplicitPolicy})
	}()
	t.Logf("held %s", meta.Reached(t))

	var mu sync.Mutex
	var released bool
	var api []*testnats.Hold
	release := func() {
		mu.Lock()
		released = true
		held := api
		mu.Unlock()
		meta.Release()
		for _, hold := range held {
			hold.Release()
		}
	}
	var leaderAtSentinel atomic.Int64
	var parkedAtSentinel atomic.Bool
	leaderAtSentinel.Store(-1)
	sentinel := r.Hooks.Hold(testnats.StreamApply, testnats.Stream(forcedSelectionStream))
	sentinel.Release()
	testnats.SetOnReached(sentinel, func() {
		leaderAtSentinel.Store(int64(r.Cluster.MetaLeader()))
		parkedAtSentinel.Store(!meta.Released())
		time.AfterFunc(forcedMetaParked, release)
	})
	read := "$JS.API.STREAM.MSG.GET." + forcedSelectionStream
	createRead := r.Hooks.Hold(testnats.APIWorker, testnats.OnServer(r.Servers.Servers[leader]), testnats.Subject(read))
	r.makeSelection(t)
	t.Logf("held %s", createRead.Reached(t))
	createRead.Release()
	if got := leaderAtSentinel.Load(); got != int64(leader) || !parkedAtSentinel.Load() {
		t.Fatalf("control: when the sentinel's write was applied the meta leader was member %d with its meta layer parked %t; want member %d, parked",
			got, parkedAtSentinel.Load(), leader)
	}

	mark := r.Hooks.Mark()
	for i, srv := range r.Servers.Servers {
		if i == leader {
			continue
		}
		hold := r.Hooks.Hold(testnats.APIWorker, testnats.OnServer(srv), testnats.Subject(read), testnats.After(mark))
		testnats.SetOnReached(hold, func() {
			mu.Lock()
			defer mu.Unlock()
			if released {
				hold.Release()
			}
		})
		mu.Lock()
		api = append(api, hold)
		mu.Unlock()
	}
	ctx := testwait.Context(t)
	id := "ses_forced_bucket_applied"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, 2)
	start, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
	if err != nil {
		t.Fatalf("the first registration after the rig was made: %v", err)
	}
	mu.Lock()
	held := append([]*testnats.Hold(nil), api...)
	mu.Unlock()
	for _, hold := range held {
		t.Logf("held %s", hold.Reached(t))
	}
	got := delivered(t, seqs, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, start, id) })
	requireDelivered(t, got, seqs, "the first registration's consumer")
}
