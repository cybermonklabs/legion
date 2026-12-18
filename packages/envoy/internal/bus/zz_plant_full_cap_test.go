//go:build odatrace

package bus

// Control rows for the full-cap row's fix, on a scratch branch only and not part of any change.
// plantLateAcks makes deliveredAfter send each ack that long after it reads the message, so the
// server has not applied a read's acks when the next call reads the consumer's floor: the state
// an R1 cluster reached in #9300's merge group (run 50194000659). Neither row is parallel: each
// installs the forced-order hook, as every row of this file does.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

var plantLateAcks time.Duration

// Main's shape: a deregistration right after the read hands the read's messages over again.
func TestForcedOrderPlantLateAcksMainShapeHandsTheReadAgain(t *testing.T) {
	forEachTopology(t, func(t *testing.T, topo forcedTopology) { plantLateAcksRow(t, topo, false) })
}

// The fix's shape: a deregistration once the server holds nothing awaiting an ack hands over
// exactly the messages published after it.
func TestForcedOrderPlantLateAcksFixShapeHandsOnlyTheNewMessages(t *testing.T) {
	forEachTopology(t, func(t *testing.T, topo forcedTopology) { plantLateAcksRow(t, topo, true) })
}

func plantLateAcksRow(t *testing.T, topo forcedTopology, waitForAcks bool) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_plant_late_acks")
	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
		return err
	}); err != nil {
		t.Fatalf("the restart: %v", err)
	}
	plantLateAcks = 2 * time.Second
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) {
		return forcedPull(t, ctx, r.consumers, restarted, s.id)
	})
	plantLateAcks = 0
	requireDelivered(t, got, s.seqs[forcedAcked:], "the restarted consumer")
	if waitForAcks {
		waitForAckPending(t, r.consumers, s.id, 0)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.consumers.Delete(ctx, s.id, nil)
		return err
	}); err != nil {
		t.Fatalf("the deregistration: %v", err)
	}
	later := r.publish(t, s.agent, 3)
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the registration: %v", err)
	}
	got = delivered(t, later, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
	if waitForAcks {
		requireDelivered(t, got, later, "the registration once the acks had landed")
		return
	}
	if !slices.Contains(got, s.seqs[forcedAcked]) {
		t.Fatalf("control did not reproduce: the registration right after the read delivered %v, want the read's messages %v again, as CI's run handed 25 to 30 again", got, s.seqs[forcedAcked:])
	}
	t.Logf("reproduced: the registration right after the read delivered %v, the read's messages %v among them", got, s.seqs[forcedAcked:])
}
