package api

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestAReplacementBacklinkListenerWaitsForItsPredecessor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		canceled int
		shutdown bool
	}{
		{name: "replacement"},
		{name: "two-canceled-replacements", canceled: 2},
		{name: "shutdown-while-waiting", canceled: 2, shutdown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			between := storetest.NewCommitBetweenReads("listen " + refs.BacklinkCountsChannel)
			rig := newBacklinkRelayRig(t, testServerOptions{
				store: tracePublicSocketStore(t, storetest.Open(t), between),
			})
			createReferenceAPIProject(t, rig.handler, "ACME")
			target := rig.issue(t, "ACME", "Counted target", nil)
			rig.settle(t)
			listenerConfig := rig.database.Pool.Config().ConnConfig
			listenerConfig.RuntimeParams["application_name"] = backlinkRelayApplicationPrefix + rig.relay.process()
			rig.relay.dial = rig.dials.wrap(func(ctx context.Context) (*pgx.Conn, error) {
				return pgx.ConnectConfig(ctx, listenerConfig)
			})

			testwait.Bubble(t, func(bubble testing.TB) {
				lifetime, shutdown := context.WithCancel(context.Background())
				rig.relay.lifetime = lifetime
				held, oldExit, nextDial, proceed := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
				between.Arm(func() {
					close(held)
					<-oldExit
				})
				dial := rig.relay.dial
				var calls atomic.Int32
				rig.relay.dial = func(ctx context.Context) (*pgx.Conn, error) {
					if calls.Add(1) > 1 {
						signalOnce(nextDial)
						select {
						case <-proceed:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return dial(ctx)
				}
				defer func() {
					shutdown()
					select {
					case <-oldExit:
					default:
						close(oldExit)
					}
					rig.relay.wait()
				}()
				ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(lifetime))
				if err != nil {
					bubble.Fatalf("mark the subscription context for the pool: %v", err)
				}
				start := func(sub string) (*gatedStream, liveSubscription) {
					stream := &heldBacklinkStream{
						gatedStream: newGatedStream(),
						caller:      model.Actor{Kind: "user", ID: "alice", Credential: personCredential, Proven: true},
						entered:     make(chan struct{}),
					}
					close(stream.gate)
					running, refusal := rig.served.startBacklinkCountView(ctx, stream, sub, backlinkSubscribe(t, sub, target).View, nil)
					if refusal != nil {
						bubble.Fatalf("start the backlink count subscription: %+v", *refusal)
					}
					first := testwait.Receive(bubble, "the registered subscription's first frame", stream.frames)
					if frame, ok := first.(LiveBacklinkCount); !ok || frame.Sub != sub || frame.Issue != target || !frame.Count.sent {
						bubble.Fatalf("the first frame is %+v, want %s's stored count of %s", first, sub, target)
					}
					return stream.gatedStream, running
				}

				_, first := start("first")
				testwait.Receive(bubble, "the old listener held after LISTEN and before it can exit", held)
				first.stop()
				for range row.canceled {
					_, canceled := start("canceled")
					canceled.stop()
				}
				stream, replacement := start("replacement")
				defer replacement.stop()
				synctest.Wait()
				if got := calls.Load(); got != 1 {
					bubble.Fatalf("the successor tried to dial while the old listener still held its backend: %d dials, want 1", got)
				}
				if connected := rig.connected(t); len(connected) != 1 {
					bubble.Fatalf("the held listener owns backends %v, want exactly one", connected)
				}
				if row.shutdown {
					shutdown()
					synctest.Wait()
					close(oldExit)
					testwait.Returns(bubble, "the canceled listener generations to exit", rig.relay.wait)
					if got := calls.Load(); got != 1 {
						bubble.Fatalf("shutdown dialed a waiting replacement: %d dials, want 1", got)
					}
					return
				}

				close(oldExit)
				testwait.Receive(bubble, "the successor to reach its dial after the old listener exits", nextDial)
				testwait.Eventually(bubble, "the predecessor's backend to close before the successor dials", func() bool {
					return len(rig.connected(t)) == 0
				})
				rig.recount(t, target)
				close(proceed)
				if got := testwait.Receive(bubble, "the post-LISTEN scan's notice of the count stored in the listener gap", stream.frames); got != liveBacklinkCount("replacement", target, nil) {
					bubble.Fatalf("the recovered frame is %+v, want a count-change notice", got)
				}
				rig.recount(t, target)
				if got := testwait.Receive(bubble, "a count stored after the successor began listening", stream.frames); got != liveBacklinkCount("replacement", target, nil) {
					bubble.Fatalf("the next frame is %+v, want a count-change notice", got)
				}
				replacement.stop()
				shutdown()
				testwait.Returns(bubble, "the listener generations to close", rig.relay.wait)
				if got := calls.Load(); got != 2 {
					bubble.Fatalf("turnover made %d dials, want the predecessor and its live successor only", got)
				}
			})
		})
	}
}
