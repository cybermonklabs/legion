//go:build odatrace

package bus

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first read of a selection bucket a rig made waits until the meta leader has applied the
// bucket (forcedRig.makeSelection). Held here, on R3, with the rig's connection on the meta leader:
// the meta leader's meta layer is parked at a consumer assignment of the notification stream, so it
// applies nothing after it, the bucket's assignment among them, while the other two members apply
// it, elect the bucket's leader and answer the create and the sentinel's write; the meta leader's
// answer to the create's own read is held, so the create takes the bucket leader's. Until the meta
// leader applies the bucket it answers any request for it "stream not found" (10059). The row
// observes the rig sleeping after a false sample of its applied-state barrier before releasing
// the meta leader. Removing the barrier, or returning early from it, fails that control before
// release, rather than making the first registration's success depend on a release timer.
// TestForcedOrderLongSessionIDsAreKeptApartAndRefusedAsToday's R3 topology failed so once at a load
// of 702 to 862: "a 253-byte id: consumer names: the selection store is missing:
// KV_envoy_session_consumers (... err_code=10059 stream not found)". The control in the row: the
// meta leader still led the meta group, with its meta layer parked, when the sentinel's write was
// applied.
func TestForcedOrderASelectionBucketIsReadOnlyOnceTheMetaLeaderHasAppliedIt(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in startForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds the meta leader and the API workers at that hook's hold
	// points (Hooks.Hold at MetaApply, StreamApply and APIWorker).
	skipOnARefusedServer(t)
	r := startForcedRig(t, forcedorder.Topologies[2])
	leader := r.Cluster.MetaLeader()
	if leader < 0 {
		t.Fatal("no member of the ready cluster leads its meta group")
	}
	// The rig's connection is the meta leader's own, the order CI met: the bucket's create and every
	// read the rig makes go through the member that refuses them while it is parked.
	r.conn = testnats.Connect(t, r.Servers.Servers[leader].URL())
	t.Cleanup(r.conn.Close)
	const parked = "forced-meta-parked"
	meta := r.Hooks.Hold(testnats.MetaApply, testnats.OnServer(r.Servers.Servers[leader]), testnats.Stream(Stream), testnats.Consumer(parked))
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	requestCtx, _ := clock.WithShownDeadline(testwait.Context(t))
	// The create is answered by the consumer's leader among the other two members; the row needs
	// only the meta leader's apply of it, held.
	go func() {
		_, _ = js.AddConsumer(Stream, &natsgo.ConsumerConfig{Durable: parked, AckPolicy: natsgo.AckExplicitPolicy}, natsgo.Context(requestCtx))
	}()
	t.Logf("held %s", meta.Reached(t))

	var leaderAtSentinel atomic.Int64
	var parkedAtSentinel atomic.Bool
	leaderAtSentinel.Store(-1)
	sentinel := r.Hooks.Hold(testnats.StreamApply, testnats.Stream(forcedSelectionStream))
	sentinel.Release() // reached and recorded, never parked
	testnats.SetOnReached(sentinel, func() {
		leaderAtSentinel.Store(int64(r.Cluster.MetaLeader()))
		parkedAtSentinel.Store(!meta.Released())
	})
	// The create's own read of the sentinel (createBucket) goes to every member's API, and the parked
	// meta leader answers it "stream not found" too, racing the bucket's leader. createBucket reads
	// again on that answer, but the meta leader stays parked until the sentinel is written, so a
	// meta leader that wins every race leaves the create waiting out its 30 s bound: CI's run
	// 45007471119 failed so ("envoy_session_consumers did not answer after its create: ... 10059
	// stream not found"), the rig's connection then on the meta leader. So the meta leader's API
	// worker is held at the bucket's first read, the create's, and the bucket leader's answer is the
	// only one the create can take. It is let go once the rig has waited for every member to apply
	// the bucket, before the first registration reads it.
	read := "$JS.API.STREAM.MSG.GET." + forcedSelectionStream
	createRead := r.Hooks.Hold(testnats.APIWorker, testnats.OnServer(r.Servers.Servers[leader]), testnats.Subject(read))
	making := make(chan uint64, 1)
	made := make(chan struct{})
	go func() {
		defer close(made)
		making <- goroutinetest.ID()
		r.makeSelection(t)
	}()
	builder := testwait.Receive(t, "the selection-bucket builder to start", making)
	builderPrefix := fmt.Sprintf("goroutine %d ", builder)
	sleepingPrefix := builderPrefix + "[sleep"
	// AwaitStreamApplied's until calls testwait.Holds, whose waitUntil sleeps only after
	// streamApplied returned false. Require that exact sleeping stack on this goroutine:
	// entering makeSelection, or entering AwaitStreamApplied before its first read, is not
	// enough. Removing the barrier, or returning early from it, fails before meta is released.
	waiting := testwait.Until(t, "the rig to wait after reading the bucket unapplied on the parked meta leader", func() (string, bool) {
		select {
		case <-made:
			t.Fatal("the rig returned before waiting for the parked meta leader to apply the bucket")
		default:
		}
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, builderPrefix) {
				return trace, strings.HasPrefix(trace, sleepingPrefix) &&
					strings.Contains(trace, "/internal/testwait.waitUntil(") &&
					strings.Contains(trace, "/internal/testnats.(*Cluster).AwaitStreamApplied(")
			}
		}
		return "the bucket builder has no live goroutine", false
	})
	t.Logf("the bucket builder waited on unapplied state:\n%s", waiting)
	if got := leaderAtSentinel.Load(); got != int64(leader) || !parkedAtSentinel.Load() {
		t.Fatalf("control: when the sentinel's write was applied the meta leader was member %d with its meta layer parked %t; want member %d, parked",
			got, parkedAtSentinel.Load(), leader)
	}
	meta.Release()
	testwait.Receive(t, "the rig to finish once the meta leader can apply the bucket", made)
	t.Logf("held %s", createRead.Reached(t))
	createRead.Release()

	mark := r.Hooks.Mark()
	var api []*testnats.Hold
	for i, srv := range r.Servers.Servers {
		if i == leader {
			continue
		}
		hold := r.Hooks.Hold(testnats.APIWorker, testnats.OnServer(srv), testnats.Subject(read), testnats.After(mark))
		// Observe each member's first read after the barrier, and release its worker only once
		// that read is reached. The bucket is applied on every member now.
		testnats.SetOnReached(hold, hold.Release)
		api = append(api, hold)
	}
	ctx := testwait.Context(t)
	id := "ses_forced_bucket_applied"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, 2)
	start, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
	if err != nil {
		t.Fatalf("the first registration after the rig was made: %v", err)
	}
	for _, hold := range api {
		t.Logf("held %s", hold.Reached(t))
	}
	got := delivered(t, r, agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, start, id) })
	requireDelivered(t, got, seqs, "the first registration's consumer")
}
