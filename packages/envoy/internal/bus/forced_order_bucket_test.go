//go:build odatrace

package bus

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first read of a selection bucket a rig made waits until the meta leader has applied the
// bucket (forcedRig.makeSelection). Held here, on R3, with the rig's connection on the meta leader:
// the meta leader's meta layer is parked at a consumer assignment of the notification stream, so it
// applies nothing after it, the bucket's assignment among them, while the other two members apply
// it, elect the bucket's leader and answer the create and the sentinel's write; the meta leader's
// answer to the create's own read is held, so the create takes the bucket leader's. Until the meta
// leader applies the bucket it answers any request for it "stream not found" (10059).
//
// Only the rig's applied-state barrier runs in a synctest bubble. It must remain blocked both
// immediately and after 10 s of fake time, with every due testwait.Poll timer allowed to run.
// Removing the barrier, or returning early from it, fails these controls before meta release.
// The sentinel's write must have applied while the same member still led the parked meta group.
// After release, a subtest on an outside goroutine waits on the real clock for the bucket to
// apply. The bubble waits for that subtest without advancing fake time, then requires the barrier
// to return.
// Bucket creation, registration and every NATS request stay outside the bubble.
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
	// The rig's connection is the meta leader's own: the bucket's create and every read the rig
	// makes go through the member that refuses them while it is parked.
	r.conn = testnats.Connect(t, r.Servers.Servers[leader].URL())
	t.Cleanup(r.conn.Close)
	const parked = "forced-meta-parked"
	meta := r.Hooks.Hold(testnats.MetaApply, testnats.OnServer(r.Servers.Servers[leader]), testnats.Stream(Stream), testnats.Consumer(parked))
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	// The create is answered by the consumer's leader among the other two members; the row needs
	// only the meta leader's apply of it, held.
	go func() {
		_, _ = js.AddConsumer(Stream, &natsgo.ConsumerConfig{Durable: parked, AckPolicy: natsgo.AckExplicitPolicy}, natsgo.Context(ctx))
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
	// The create's own read of the sentinel (createBucket) goes to every member's API. The parked
	// meta leader answers it "stream not found", racing the bucket's leader. Repeated refusals can
	// prevent the create from answering. Hold its API worker at that first read so the create takes
	// the bucket leader's answer. Release it after every member has applied the bucket, before the
	// first registration reads it.
	read := "$JS.API.STREAM.MSG.GET." + forcedSelectionStream
	createRead := r.Hooks.Hold(testnats.APIWorker, testnats.OnServer(r.Servers.Servers[leader]), testnats.Subject(read))
	inner := r.applied
	r.applied = func(_ testing.TB, barrier func(testing.TB)) {
		released := make(chan struct{})
		applied := make(chan struct{})
		release := sync.OnceFunc(func() {
			meta.Release()
			close(released)
		})
		go func() {
			defer close(applied)
			<-released
			// Only a test's own goroutine may end it (testing.T.FailNow), so the wait runs in a
			// subtest of its own, whose give-up fails that subtest.
			t.Run("every member applies the bucket", func(t *testing.T) {
				r.Cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, forcedSelectionStream)
			})
		}()
		finish := func() {
			release()
			<-applied
		}
		defer finish()
		testwait.Bubble(t, func(bt testing.TB) {
			// Release and join even if a control fails, before the bubble joins its barrier.
			defer finish()
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				inner(bt, barrier)
			}()
			synctest.Wait()
			select {
			case <-returned:
				bt.Fatalf("the applied-state barrier returned immediately or was omitted: meta leader's meta layer still parked %t", !meta.Released())
			default:
			}
			testwait.Idle(bt, 10*time.Second, "AwaitStreamApplied's until uses the testwait.Poll timer after a false read.")
			select {
			case <-returned:
				bt.Fatalf("the applied-state barrier returned early within 10 s of fake time: meta leader's meta layer still parked %t", !meta.Released())
			default:
			}
			if got := leaderAtSentinel.Load(); got != int64(leader) || !parkedAtSentinel.Load() {
				bt.Fatalf("control: when the sentinel's write was applied the meta leader was member %d with its meta layer parked %t; want member %d, parked",
					got, parkedAtSentinel.Load(), leader)
			}
			release()
			// This outside channel holds fake time still until the real apply completes.
			<-applied
			testwait.Receive(bt, "the applied-state barrier to return once every member has applied the bucket", returned)
		})
		if t.Failed() {
			t.FailNow()
		}
	}
	r.makeSelection(t)
	if !meta.Released() {
		t.Fatal("makeSelection returned without running its applied-state barrier: the meta leader's meta layer is still parked")
	}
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
