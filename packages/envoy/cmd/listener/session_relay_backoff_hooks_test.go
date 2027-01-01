//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARelayBackoffAfterAHealthyRunStartsAgainFromTheFirst(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_relay_backoff_reset_")
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed create", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitCreateFailure(t, failed)
		}
	}
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	fake.Advance(relayRetryMax + time.Second)
	name, _ := bus.SessionConsumerName(sessionID)
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("delete the consumer of %s under its pull: %v", sessionID, err)
	}
	now := fake.Now()
	first, doubled := now.Add(relayRetryFirst), now.Add(8*relayRetryFirst)
	testwait.Until(t, "the relay to arm its retry backoff after the pull's end", func() (string, bool) {
		armed := fake.Armed()
		if slices.ContainsFunc(armed, doubled.Equal) {
			t.Fatalf("after a healthy run of %s, the relay's retry backoff is %s, want %s: the backoff its failed creates doubled was never put back",
				relayRetryMax+time.Second, doubled.Sub(now), relayRetryFirst)
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, first.Equal)
	})
}

func TestARelayBackoffAfterARunWhosePullStalledKeepsItsDoubledWait(t *testing.T) {
	t.Parallel()
	pulls := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	rig, fake, link := newUnownedRelayRigWithProxiedPullClock(t, pulls)
	rig.relays.setOwned(endlessTerm())
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, "ses_relay_backoff_stall_")
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed create", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitCreateFailure(t, failed)
		}
	}
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	withholdNextSessionPull(t, link, sessionID)
	stall := pulls.AwaitArmed(t, "the restarted pull's stall", 1)[0]
	silence := max(stall.Sub(pulls.Now()), relayRetryMax)
	fake.Advance(silence)
	testwait.Until(t, "a move of the pull's clock while its stall is armed", func() (string, bool) {
		armed, moved := pulls.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			return now.Add(silence), slices.ContainsFunc(armed, stall.Equal)
		})
		return fmt.Sprintf("armed %v", armed), moved
	})
	now := fake.Now()
	first, doubled := now.Add(relayRetryFirst), now.Add(8*relayRetryFirst)
	testwait.Until(t, "the relay to arm its retry backoff after the pull's stall", func() (string, bool) {
		armed := fake.Armed()
		if slices.ContainsFunc(armed, first.Equal) {
			t.Fatalf("after a run whose pull last heard the server as it started and then stalled, %s on, the relay's retry backoff is %s, want %s: the stall's silence counted as serving and put back the backoff its failed creates doubled",
				silence, relayRetryFirst, doubled.Sub(now))
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, doubled.Equal)
	})
}

func TestARelayRunWhoseClocksMoveBetweenItsTwoReadsKeepsItsDoubledWait(t *testing.T) {
	t.Parallel()
	pulls := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	rig, fake, link := newUnownedRelayRigWithProxiedPullClock(t, pulls)
	var gap struct {
		stall atomic.Int64
		moved atomic.Bool
	}
	rig.relays.clock = clocktest.WithNow(fake, func() time.Time {
		if at := gap.stall.Load(); at != 0 && pulls.Now().UnixNano() >= at && gap.moved.CompareAndSwap(false, true) {
			fake.Advance(relayRetryMax)
			pulls.Advance(relayRetryMax)
		}
		return fake.Now()
	})
	rig.relays.setOwned(endlessTerm())
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, "ses_relay_clock_gap_")
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed create", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitCreateFailure(t, failed)
		}
	}
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	withholdNextSessionPull(t, link, sessionID)
	stall := pulls.AwaitArmed(t, "the restarted pull's stall behind its held request", 1)[0]
	silence := max(stall.Sub(pulls.Now()), relayRetryMax)
	gap.stall.Store(stall.UnixNano())
	fake.Advance(silence)
	testwait.Until(t, "a move of the silent pull's clock while its stall is armed", func() (string, bool) {
		armed, moved := pulls.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			return now.Add(silence), slices.ContainsFunc(armed, stall.Equal)
		})
		return fmt.Sprintf("armed %v", armed), moved
	})

	testwait.Until(t, "the relay to keep its doubled retry after the clock-sampling pause", func() (string, bool) {
		armed := fake.Armed()
		now := fake.Now()
		first, doubled := now.Add(relayRetryFirst), now.Add(8*relayRetryFirst)
		if slices.ContainsFunc(armed, first.Equal) {
			t.Fatalf("after a stalled pull, the relay armed %s, want %s: time between its two clock readings counted as serving",
				relayRetryFirst, doubled.Sub(now))
		}
		return fmt.Sprintf("now %s, armed %v", now, armed), slices.ContainsFunc(armed, doubled.Equal)
	})
}

func injectRestartLosses(t *testing.T, rig *relayRig, sessionID string, losses int32) (*atomic.Int32, <-chan int32) {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	var attempts atomic.Int32
	calls := make(chan int32, 16)
	consumers := rig.deps.consumers.consumers
	consumers.SetInfoFault(func(consumer string) error {
		if consumer != name {
			return nil
		}
		n := attempts.Add(1)
		select {
		case calls <- n:
		default:
		}
		if n <= losses {
			return bus.ErrRequestLostWithConnection
		}
		return nil
	})
	t.Cleanup(func() { consumers.SetInfoFault(nil) })
	return &attempts, calls
}

func TestARelayBacksOffAQuickSecondInjectedLoss(t *testing.T) {
	t.Parallel()

	t.Run("quick second loss arms backoff and doubles", func(t *testing.T) {
		t.Parallel()
		rig, fake := newRelayRigOnFakeClock(t)
		sessionID := "ses_relay_quick_loss_" + id.New()
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		first, firstSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), first)
		awaitAcked(t, rig.consumers, sessionID, firstSeq)

		attempts, calls := injectRestartLosses(t, rig, sessionID, 3)

		rig.relays.registered(sessionID, true, rig.deps.consumers.mark(), relayConsumerFloor{})

		testwait.Receive(t, "the relay's first injected loss", calls)
		testwait.Receive(t, "the relay's immediate restart after its first loss", calls)

		firstBackoff := awaitBackoff(t, fake, attempts, "second quick loss", relayRetryFirst, 2)

		fake.Set(firstBackoff)
		testwait.Receive(t, "the relay's third restart after the first backoff", calls)

		secondBackoff := awaitBackoff(t, fake, attempts, "third quick loss", 2*relayRetryFirst, 3)

		fake.Set(secondBackoff)
		testwait.Receive(t, "the relay's fourth restart after the doubled backoff", calls)
		second, secondSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), second)
		awaitAcked(t, rig.consumers, sessionID, secondSeq)
	})

	t.Run("lock-queued delay does not mask a quick loss", func(t *testing.T) {
		t.Parallel()
		rig, fake := newRelayRigOnFakeClock(t)
		sessionID := "ses_relay_lock_wait_" + id.New()
		agent := contracts.LegacyAgentSubject(sessionID)
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		locks := &rig.deps.consumers.locks
		locked := make(chan func(), 1)
		t.Cleanup(func() {
			select {
			case unlock := <-locked:
				unlock()
			default:
			}
		})
		var once sync.Once
		rig.relays.beforeReconnectWait = func(id string) {
			if id == sessionID {
				once.Do(func() { locked <- sync.OnceFunc(locks.lock(sessionID)) })
			}
		}
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		first, firstSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), first)
		awaitAcked(t, rig.consumers, sessionID, firstSeq)

		attempts, calls := injectRestartLosses(t, rig, sessionID, 2)

		rig.relays.registered(sessionID, true, rig.deps.consumers.mark(), relayConsumerFloor{})

		testwait.Receive(t, "the relay's first injected loss", calls)
		unlock := testwait.Receive(t, "the row to hold the session's lock before the relay restarts after its first loss", locked)
		t.Cleanup(unlock)
		awaitLockUsers(t, locks, sessionID, 2)

		fake.Advance(2 * relayRetryFirst)
		unlock()

		testwait.Receive(t, "the relay's lock-delayed restart to hit its injected loss", calls)

		backoff := awaitBackoff(t, fake, attempts, "lock-delayed second quick loss", relayRetryFirst, 2)

		fake.Set(backoff)
		testwait.Receive(t, "the relay's recovery restart after the lock-delayed backoff", calls)
		second, secondSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), second)
		awaitAcked(t, rig.consumers, sessionID, secondSeq)
	})
}
