package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const (
	servingHolder = "ses_serving_holder"
	servingTaker  = "ses_serving_taker"
	servingRole   = "serving-role"
)

func startServingTakeover(t *testing.T, rig *copiesRig, n int) (*sessionStandIn, []string) {
	t.Helper()
	holder := rig.startHolder(t, servingHolder)
	rig.claim(t, servingHolder, servingRole, false)
	var unread []string
	for i := range n {
		unread = append(unread, rig.publish(t, servingRole, "", fmt.Sprintf("unread role message %d", i+1), servingHolder))
	}
	holder.receive(t, n)
	awaitAckState(t, rig.consumers, servingHolder, n, 0)
	rig.crash(t, servingHolder, holder)
	taker := rig.startTaker(t, servingTaker)
	rig.claim(t, servingTaker, servingRole, false)
	return taker, unread
}

func servingRecords(t *testing.T, rig *copiesRig) []bus.StoredTakeoverRecord {
	t.Helper()
	records, err := rig.harness.client.TakeoverRecords(rig.ctx, servingRole)
	if err != nil {
		t.Fatalf("read the takeover records of %s: %v", servingRole, err)
	}
	return records
}

func servingRequireOnce(t *testing.T, rig *copiesRig, received copiesReceived, eventIDs []string) {
	t.Helper()
	for _, eventID := range eventIDs {
		if n := received[eventID]; n != 1 {
			t.Errorf("%s received event %s %d times; want exactly once", servingTaker, eventID, n)
		}
		if n := rig.keptCopiesOf(t, servingRole, eventID); n != 1 {
			t.Errorf("role %s's kept lane holds %d copies of %s; want exactly one", servingRole, n, eventID)
		}
	}
}

// The claim route's pass on a standby and the lease holder's sweep pass run over the same unread
// role messages at once, each pod with its own role guards and its own ledger boot, both passes
// held until each has reached its first copy: the role's kept lane holds one copy of each message
// and the new holder receives each exactly once. What makes the two passes one is the copy's own
// identity: its message id (takenCopyIdentity), which the stream's duplicate window keeps for 72
// hours, and its minted dedupe key (takenFrameDedupeKey), which names the forward to the holder.
func TestAClaimRoutePassOnAStandbyAndTheHoldersSweepPassGiveTheNewHolderEachMessageOnce(t *testing.T) {
	t.Parallel()
	rig := newCopiesRig(t)
	met := make(chan struct{})
	var arrivals atomic.Int32
	arrive := func() {
		if arrivals.Add(1) == 2 {
			close(met)
		}
	}
	meet := func(first *sync.Once) func(string, string, uint64) error {
		return func(string, string, uint64) error {
			first.Do(func() {
				arrive()
				select {
				case <-met:
				case <-rig.ctx.Done():
				}
			})
			return nil
		}
	}
	var holderFirst, standbyFirst sync.Once
	const busyPause = 500 * time.Millisecond
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayCopy:         copiesRelayCopyHeld(servingRole),
		skipClaimHandover: func(string) bool { return true },
		beforeCopy:        meet(&holderFirst),
		laneBusyPause:     busyPause,
	})
	standby := *rig.deps.delivery
	standby.roleKeepDrains = newRoleKeepGuards()
	standby.ledger = testDeliveryLedger(t, rig.harness.client.Conn, "test-machine", "boot-standby")
	standby.takeoverFaults = &takeoverFaultHooks{}
	standby.takeoverFaults.set.Store(&takeoverFaultSet{
		relayCopy:     copiesRelayCopyHeld(servingRole),
		beforeCopy:    meet(&standbyFirst),
		laneBusyPause: busyPause,
	})
	taker, unread := startServingTakeover(t, rig, 3)
	records := servingRecords(t, rig)
	if len(records) != 1 {
		t.Fatalf("the stream holds %d takeover records of %s; want the claim's one", len(records), servingRole)
	}

	sweep := keptSweepConfig(*rig.deps.delivery, rig.relays)
	var passes sync.WaitGroup
	passes.Add(2)
	go func() {
		defer passes.Done()
		runTakenRoleDrain(context.Background(), standby, servingRole)
	}()
	go func() {
		defer passes.Done()
		release, held := sweep.roleKeepDrains.tryHold(servingRole)
		if !held {
			t.Errorf("the holder's sweep could not take role %s's guard", servingRole)
			arrive()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), roleKeepHandoverWindow)
		defer cancel()
		handOverSweptRole(ctx, sweep, servingRole, records, nil, release)
	}()
	testwait.Returns(t, "the claim route's pass and the holder's sweep pass to end", passes.Wait)
	select {
	case <-met:
	default:
		t.Fatal("the two passes never both reached a copy, so they did not run over the messages at once")
	}

	received := rig.watch(t, taker, servingTaker, servingRole, unread...)
	servingRequireOnce(t, rig, received, unread)
}

type servingHandoverClock struct {
	clock.Clock
	window *clocktest.Fake
}

func (c servingHandoverClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == roleKeepHandoverWindow {
		return c.window.WithTimeout(ctx, d)
	}
	return c.Clock.WithTimeout(ctx, d)
}

// The claim route's pass runs on past the request that started it, under its handover window and
// not the request's bound (runTakenRoleDrain): a pass the window ends while it is still copying
// stores no copy after that, and its record stands as its last write left it. The holder's sweep
// then goes on from there, and the new holder receives each message exactly once.
func TestAClaimRoutePassCutByItsHandoverWindowLeavesTheRestToTheHoldersSweep(t *testing.T) {
	rig := newCopiesRig(t)
	window := clocktest.New(time.Now())
	rig.deps.delivery.clock = servingHandoverClock{Clock: rig.deps.delivery.clk(), window: window}
	var copies atomic.Int32
	secondCopy := make(chan struct{})
	resume := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	defer letGo()
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayCopy: copiesRelayCopyHeld(servingRole),
		beforeCopy: func(role, _ string, _ uint64) error {
			if role == servingRole && copies.Add(1) == 2 {
				close(secondCopy)
				select {
				case <-resume:
				case <-rig.ctx.Done():
					return rig.ctx.Err()
				}
			}
			return nil
		},
	})
	taker, unread := startServingTakeover(t, rig, 3)
	testwait.Receive(t, "the claim route's pass to reach its second copy", secondCopy)
	window.AwaitArmedAt(t, "the claim route's handover deadline", window.Now().Add(roleKeepHandoverWindow))
	window.Advance(roleKeepHandoverWindow)
	letGo()
	rig.awaitHandoverIdle(t, servingRole)

	t.Run("case: the claim route's pass stored no copy after its window ended", func(t *testing.T) {
		if n := rig.keptCopiesOf(t, servingRole, unread[0]); n != 1 {
			t.Errorf("role %s's kept lane holds %d copies of %s, which the pass copied inside its window; want 1", servingRole, n, unread[0])
		}
		for _, eventID := range unread[1:] {
			if n := rig.keptCopiesOf(t, servingRole, eventID); n != 0 {
				t.Errorf("role %s's kept lane holds %d copies of %s after the claim route's pass; want none: its window ended before that copy", servingRole, n, eventID)
			}
		}
	})

	sweepOnce(rig.ctx, keptSweepConfig(*rig.deps.delivery, rig.relays))
	received := rig.watch(t, taker, servingTaker, servingRole, unread...)
	t.Run("case: the holder's sweep went on from what the pass left, and the new holder received each message exactly once", func(t *testing.T) {
		servingRequireOnce(t, rig, received, unread)
	})
}
