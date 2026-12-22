package api

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// heldBacklinkStream is a gatedStream for one backlink_count subscription: it identifies a caller
// whose right mayReadBacklinkCount resolves, closes entered when the first SendWait reaches the
// gate (after place), and then delegates to gatedStream.
type heldBacklinkStream struct {
	*gatedStream
	caller  model.Actor
	entered chan struct{}
	enter   sync.Once
}

func (s *heldBacklinkStream) SendWait(ctx context.Context, frame any) error {
	s.enter.Do(func() { close(s.entered) })
	return s.gatedStream.SendWait(ctx, frame)
}

func (s *heldBacklinkStream) Caller() model.Actor { return s.caller }

// TestBacklinkCountFollowDoesNotRaceWithNoticeDeliveryWhileFirstFrameIsHeld holds a subscription
// inside its initial SendWait (after place has handed the position map to the relay), delivers a
// real stored count so the relay worker updates subscription.position under mu and signals
// subscription.send, and then releases the initial SendWait. Both the first frame and the notice
// must arrive cleanly with no unsynchronized read of the shared position map in follow.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestBacklinkCountFollowDoesNotRaceWithNoticeDeliveryWhileFirstFrameIsHeld(t *testing.T) {
	// Discard logs so deliver's notice log performs no stderr syscall.Write after updating
	// subscription.position, which would otherwise share syscall.ioSync with recount's Postgres
	// reads and mask an unsynchronized read of position in follow under -race.
	logtest.SetDefault(t, slog.DiscardHandler)

	rig := newBacklinkRelayRig(t, testServerOptions{})
	createReferenceAPIProject(t, rig.handler, "ACME")
	target := rig.issue(t, "ACME", "Counted target", nil)
	host := rig.issue(t, "ACME", "Discussion host", nil)
	rig.cite(t, host, target)
	rig.settle(t)
	beforeGen := rig.generation(t, target, rig.definition)
	if beforeGen == 0 {
		t.Fatalf("initial generation of %s = 0, want a stored count before subscribing", target)
	}
	// The first frame carries the count stored before the subscription reads it, which the held
	// SendWait sends after the recount below has moved the stored count.
	stored := storedCount(t, rig.handler, target, "alice")
	firstCount, err := strconv.Atoi(stored)
	if err != nil {
		t.Fatalf("alice's stored read of %s answers %s, want a number", target, stored)
	}

	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := &heldBacklinkStream{
		gatedStream: newGatedStream(),
		caller:      model.Actor{Kind: "user", ID: "alice", Credential: personCredential, Proven: true},
		entered:     make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(stream.gate) })
	running, refusal := rig.served.startBacklinkCountView(ctx, stream, "b", backlinkSubscribe(t, "b", target).View, nil)
	if refusal != nil {
		t.Fatalf("start backlink_count view: %+v", *refusal)
	}
	stopOnCleanup(t, "backlink_count", running)
	testcleanup.Add(t, release)

	testwait.Receive(t, "the backlink_count subscription to reach its initial SendWait", stream.entered)
	rig.listening(t)
	rig.scans(t, 1)

	// Read the subscription handle before recount so waiting for delivery never acquires relay.mu
	// after send updates subscription.position.
	var subscription *backlinkCountSub
	rig.relay.mu.Lock()
	if g := rig.relay.generation; g != nil {
		for candidate := range g.subs[target] {
			subscription = candidate
		}
	}
	rig.relay.mu.Unlock()
	if subscription == nil {
		t.Fatalf("the relay holds no subscription for %s", target)
	}

	rig.recount(t, target)
	// Observing len(subscription.send) confirms send updated subscription.position and signaled
	// the subscription without introducing a happens-before edge before follow resumes.
	testwait.Until(t, "the relay worker to signal the held subscription after updating its position", func() (int, bool) {
		queued := len(subscription.send)
		return queued, queued > 0
	})

	release()

	wantFirst := liveBacklinkCount("b", target, &refs.StoredBacklinkCount{Count: firstCount, Stored: true})
	if got := stream.next(t, "the first backlink_count frame"); got != wantFirst {
		t.Fatalf("first frame = %+v, want %+v", got, wantFirst)
	}
	wantNotice := liveBacklinkCount("b", target, nil)
	if got := stream.next(t, "the notice delivered while the first frame was held"); got != wantNotice {
		t.Fatalf("second frame = %+v, want %+v", got, wantNotice)
	}
	if afterGen := rig.generation(t, target, rig.definition); afterGen <= beforeGen {
		t.Fatalf("recount generation = %d, want > %d", afterGen, beforeGen)
	}
}
