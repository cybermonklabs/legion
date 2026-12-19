package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ambiguousWithdrawalReachesReturningHolderOnce(t *testing.T) {
	t.Parallel()
	const prefix = "ambiguous_withdrawal_reaches_returning_holder_once"
	rig := newCrashRig(t)
	const a, b, role, message = "ses_ambiguous_a", "ses_ambiguous_b", "ambiguous-withdrawal", "a withdrawn frame whose former holder returns"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	rig.gone(b)
	first, retry := make(chan struct{}), make(chan struct{})
	firstGate, retryGate := make(chan struct{}), make(chan struct{})
	letFirst := sync.OnceFunc(func() { close(firstGate) })
	letRetry := sync.OnceFunc(func() { close(retryGate) })
	t.Cleanup(letFirst)
	t.Cleanup(letRetry)
	var attempts atomic.Int32
	hold := func(item contracts.Envelope) {
		if item.PayloadSummary != message || item.KeptAt != nil {
			return
		}
		switch attempts.Add(1) {
		case 1:
			close(first)
			<-firstGate
		case 2:
			close(retry)
			<-retryGate
		}
	}
	rig.hold.Store(&hold)
	cfg := rig.cfg()
	realKeep := cfg.keepPublish
	var lost atomic.Bool
	keep := func(ctx context.Context, subject string, item contracts.Envelope, id string, keepHeaders bus.Keep) (bus.StoredAck, error) {
		ack, err := realKeep(ctx, subject, item, id, keepHeaders)
		if err == nil && subject == bus.KeptRoleSubject(role) && isWithdrawnFrame(item.DedupeKey, id, role) && lost.CompareAndSwap(false, true) {
			return bus.StoredAck{}, fmt.Errorf("%w: the stored withdrawal's answer was lost", bus.ErrUnacknowledged)
		}
		return ack, err
	}
	cfg.keepPublish = keep
	cfg.roleForwards.cfg.keepPublish = keep
	var reads atomic.Int32
	setTakeoverFaults(t, cfg, takeoverFaultSet{keptMarkRead: func(r string, _ uint64) error {
		if r == role && reads.Add(1) == 1 {
			return errors.New("the stored mark's read did not answer")
		}
		return nil
	}})
	item := rig.onLane(role, message)
	testwait.Receive(t, prefix+": first forward before store", first)
	rig.claim(rig.away, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	letFirst()
	testwait.Receive(t, prefix+": pinned retry after the ambiguous withdrawal", retry)
	if !lost.Load() || reads.Load() == 0 || cfg.roleForwards.outstanding() != 1 {
		t.Fatalf("%s: ambiguous withdrawal did not retain its one message: lost=%t reads=%d outstanding=%d", prefix, lost.Load(), reads.Load(), cfg.roleForwards.outstanding())
	}
	frame := rig.awaitStored(contracts.LegacyAgentSubject(a), item.EventID, prefix+": former holder's withdrawn frame")
	back := comeBack(t, rig, a, role, message, frame.seq, true)
	letRetry()
	cfg.roleForwards.settled(t)
	frames := framesOf(rig.throughHandover(back, a, role), message)
	if len(frames) != 1 || frames[0].item.EventID != item.EventID {
		t.Fatalf("%s: returning holder relayed %d deliveries before the marker, want one of %s; frames=%v", prefix, len(frames), item.EventID, frameEvents(frames))
	}
	awaitAcked(t, rig.consumers, a, frames[0].seq)
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("%s: withdrawal marks=%d, want one", prefix, marks)
	}
}
