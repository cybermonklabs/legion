package main

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// injectRestartLosses fails the next losses info reads for sessionID's consumer with
// ErrRequestLostWithConnection and reports each read through the returned counter and channel.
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

// awaitBackoff waits for the retry timer without allowing another restart before the clock moves.
func awaitBackoff(t *testing.T, fake *clocktest.Fake, attempts *atomic.Int32, loss string, backoff time.Duration, wantAttempts int32) time.Time {
	t.Helper()
	deadline := fake.Now().Add(backoff)
	fake.AwaitArmedWhere(t, "the relay to arm retry backoff after its "+loss, func(armed []time.Time) bool {
		if n := attempts.Load(); n > wantAttempts {
			t.Fatalf("%s restarted immediately instead of waiting retry backoff %s (%d restart attempts before the clock moved)", loss, backoff, n)
		}
		return slices.ContainsFunc(armed, deadline.Equal)
	})
	return deadline
}

// A relay whose second consecutive connection loss ends within relayRetryFirst of its restart
// taking the session's lock, with no frame sent since, waits out the retry backoff instead of
// restarting at once, and doubles that backoff on further quick losses. Time spent queued behind
// the session's lock before restart admission does not count as run time and cannot mask a quick
// loss.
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

		// A new epoch registered after the run's last restart replaces the running run
		// (sessionRelays.apply, relayRun.restartedBefore): the run in its place has no loss behind
		// it, and its restart's consumer info read is its first injected loss.
		rig.relays.registered(sessionID, true, rig.deps.consumers.mark())

		// First loss restarts at once without waiting on the fake clock.
		testwait.Receive(t, "the relay's first injected loss", calls)
		// Second consecutive quick loss arrives before the clock moves.
		testwait.Receive(t, "the relay's immediate restart after its first loss", calls)

		firstBackoff := awaitBackoff(t, fake, attempts, "second quick loss", relayRetryFirst, 2)

		// Advancing the fake clock by relayRetryFirst admits the third restart, whose quick loss
		// doubles the retry backoff to 2*relayRetryFirst.
		fake.Set(firstBackoff)
		testwait.Receive(t, "the relay's third restart after the first backoff", calls)

		secondBackoff := awaitBackoff(t, fake, attempts, "third quick loss", 2*relayRetryFirst, 3)

		// Advancing the fake clock by 2*relayRetryFirst admits the fourth restart, which succeeds
		// and resumes delivery.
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
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		first, firstSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), first)
		awaitAcked(t, rig.consumers, sessionID, firstSeq)

		attempts, calls := injectRestartLosses(t, rig, sessionID, 1)

		locks := &rig.deps.consumers.locks
		unlock := sync.OnceFunc(locks.lock(sessionID))
		t.Cleanup(unlock)

		// First loss: the running pull reconnects. The relay restarts immediately and queues
		// behind the held session lock.
		if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
			t.Fatalf("force reconnect on the session-consumer connection: %v", err)
		}
		awaitLockUsers(t, locks, sessionID, 2)

		// Advance the fake clock past relayRetryFirst while the restart waits for the lock, then
		// release the lock so the restart acquires it and immediately fails with an injected loss.
		fake.Advance(2 * relayRetryFirst)
		unlock()

		testwait.Receive(t, "the relay's lock-delayed restart to hit its injected loss", calls)

		backoff := awaitBackoff(t, fake, attempts, "lock-delayed second quick loss", relayRetryFirst, 1)

		// Advancing the fake clock by relayRetryFirst admits the next restart, which succeeds and
		// resumes delivery.
		fake.Set(backoff)
		testwait.Receive(t, "the relay's recovery restart after the lock-delayed backoff", calls)
		second, secondSeq := rig.storeEvent(t, agent)
		requireFrames(t, standIn.receive(t, 1), second)
		awaitAcked(t, rig.consumers, sessionID, secondSeq)
	})
}
