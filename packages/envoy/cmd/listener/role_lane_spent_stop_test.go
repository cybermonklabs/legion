package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pausedForwardWindow arms the real forward's window on Fake, then holds the call
// before it enters the bus. The row spends that window and stops the lane before
// releasing it, as a process paused before its publish can meet the stop.
type pausedForwardWindow struct {
	*clocktest.Fake
	release <-chan struct{}
}

func (c pausedForwardWindow) WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	window, cancel := c.Fake.WithTimeout(parent, timeout)
	<-c.release
	return window, cancel
}

// A stop that meets a forward's spent window before its publish keeps the message
// for the role's next holder. The actual bus, not a fabricated error, proves that
// nothing was sent; the stopped forwarder keeps one copy with no exception, and
// the next holder receives that copy once through its session consumer and relay.
func TestAForwardWhoseWindowIsSpentBeforeItsPublishAtTheStopIsKeptForTheNextHoldersRelay(t *testing.T) {
	// Not parallel: roleForwarder.keepHeldNow gives the final keep a 1.75 s deadline.
	rig := newCrashRig(t)
	const role, first, second = "spent-window-at-stop", "ses_spent_stop_first", "ses_spent_stop_second"
	holder := rig.relayed(first, answerDone)
	rig.claim(rig.mux, first, role)
	next := rig.relayed(second, answerDone)
	fake := clocktest.New(time.Now())
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	var attempts atomic.Int32
	answered := make(chan error, 1)
	cfg := rig.cfg()
	cfg.now, cfg.clock = fake.Now, fake
	forward := startRoleForward(rig.harness.client, pausedForwardWindow{Fake: fake, release: gate})
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		attempts.Add(1)
		wait, err := forward(ctx, subject, item, msgID, timeout, keep, bound)
		answered <- err
		return wait, err
	}
	cfg = wireTestRoleForwarder(t, cfg)
	probe := exceptionProbe(t, rig.harness.client)
	item, msg := laneMessage(t, role, "spent-window-at-stop")
	// Keep the kept-lane reader paused through the stop, then let the next holder's
	// claim release it. Otherwise this still-running rig could hand the kept copy
	// straight back to the former holder before the test changes the claim.
	rig.idle(rig.cfg(), role)
	releaseKept, held := cfg.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatal("the kept-lane reader could not be paused before the stop")
	}
	releaseKept = sync.OnceFunc(releaseKept)
	defer releaseKept()

	coreNATSDeliveryHandler(cfg)(msg)
	fake.AwaitArmedAt(t, "the forward's window before its publish", fake.Now().Add(listenerLaneForwardTimeout))
	fake.Advance(listenerLaneForwardTimeout)
	cfg.roleForwards.stopHolding()
	release()
	if err := testwait.Receive(t, "the real bus to answer the spent forward window", answered); !errors.Is(err, bus.ErrWindowEndedBeforePublish) || !errors.Is(err, bus.ErrNotSent) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the forward's answer is %v, want a deadline spent before the publish, marked ErrWindowEndedBeforePublish and ErrNotSent", err)
	}
	cfg.roleForwards.keepHeldNow()
	cfg.roleForwards.settled(t)

	logs := rig.harness.logs.String()
	if kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID}); len(kept) != 1 || kept[0]["reason"] != string(roleKeptAtShutdown) {
		t.Fatalf("the message's kept lines are %v, want one naming %s:\n%s", kept, roleKeptAtShutdown, logs)
	}
	if forwarded := countLogged(logs, hourForwardLine, item.EventID); forwarded != 0 {
		t.Errorf("the message ended forwarded %d times, want none: its window was spent before the publish", forwarded)
	}
	if got := attempts.Load(); got != 1 {
		t.Errorf("the lane made %d forward attempts, want 1: the stop keeps the unsent message", got)
	}
	if stored := storedOnSubjects(t, rig.harness.client, contracts.LegacyAgentSubject(first), first); stored != 0 {
		t.Errorf("the former holder's subject holds %d copies, want none: no forward was published", stored)
	}
	if stored := storedOnSubjects(t, rig.harness.client, bus.KeptRoleSubject(role), role); stored != 1 {
		t.Errorf("the role's kept lane holds %d copies, want one for its next holder", stored)
	}
	if errorLines := errorLinesOf(logs, item.EventID); len(errorLines) != 0 {
		t.Errorf("the message's ERROR lines are %v, want none at the stop:\n%s", errorLines, logs)
	}
	noException(t, probe)

	rig.claim(rig.mux, second, role)
	releaseKept()
	for _, recipient := range []struct {
		session string
		standIn *sessionStandIn
		want    int
	}{{first, holder, 0}, {second, next, 1}} {
		copies := 0
		for _, frame := range rig.throughHandover(recipient.standIn, recipient.session, role) {
			if frame.item.EventID == item.EventID {
				copies++
			}
		}
		if copies != recipient.want {
			t.Errorf("%s's relay delivered %s %d times, want %d", recipient.session, item.EventID, copies, recipient.want)
		}
	}
	noException(t, probe)
}
