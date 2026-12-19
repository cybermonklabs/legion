package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayRestartLost and relayPullLost are the lines a relay writes when a restart's consumer call,
// or its pull, lost its connection (sessionRelays.connectionLost).
const (
	relayRestartLost = "session relay lost its NATS connection to restart the session's consumer; it restarts at the ack floor once the connection is back"
	relayPullLost    = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
)

// A relay whose second loss in a row comes within relayRetryFirst of the time its restart took the
// session's lock, with no frame sent since, waits out the retry backoff once the connection is back
// rather than restarting at once, and the time that restart waited in line for the session's lock
// is no part of how quickly it was lost (relayRun.lockedAt). Both losses come through a real cut
// of the session-consumer connection, at a proxy the row cuts, where the injected rows below
// (TestARelayBacksOffAQuickSecondInjectedLoss) fail a consumer read instead. The first loss is the
// pull's: the relay waits for the connection holding nothing, and once it is back restarts at once,
// which takes the session's lock the row holds. While that restart waits in line the row cuts the
// connection again and moves the relay's clock 1.1 s, past relayRetryFirst, then lets the lock go:
// the restart's consumer call answers the loss at once (the session consumers answer a request made
// while their connection is down with the loss, unsent), the second loss in a row, quick from the
// lock. The row takes the session's lock back as the restart lets it go, so a restart made with no
// backoff waits in line for it again, and restores the connection once the relay has logged the
// loss. Then either the relay arms its retry wait on the fake, relayRetryFirst from now, or its next
// restart joins the session's lock: the first passes the row, the second fails it.
//
// The controls are the relay without the quick-loss backoff, which restarts at once after every
// reconnect, and the loss timed from before the restart's wait in line: that restart reads as a
// loss 1.1 s after its run began, no quick one, and restarts at once too. Either fails the row at
// the next restart's wait for the lock.
func TestARelayWhoseRestartWaitsInLineStillBacksOffAQuickSecondLoss(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	t.Cleanup(proxy.Restore)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	// Prompt reconnect shortens nats.go's own retry timer for the session-consumer connection alone.
	// The row waits for each reconnect it needs and never reads how long it took.
	consumerRig := newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, []bus.ConnectOption{bus.WithPromptReconnect()})
	sessionID := "ses_relay_quick_loss_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	consumerRig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig := startUnownedRelayRig(t, consumerRig, url, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.setOwned(true)
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), first)
	awaitAcked(t, rig.consumers, sessionID, firstSeq)

	locks := &rig.deps.consumers.locks
	// release lets the session's lock go when the row holds it, nil while it does not. The row
	// lets it go at its end before the relays stop, so no restart in line for it keeps their stop
	// waiting (cleanups run last first).
	release := locks.lock(sessionID)
	t.Cleanup(func() {
		if release != nil {
			release()
		}
	})
	logged := func(line string) int {
		return len(linesIn(rig.harness.logs.String(), line, map[string]any{"session_id": sessionID}))
	}

	// The first loss: the pull's. Once the connection is back the relay restarts at once, and
	// that restart waits in line for the lock the row holds.
	proxy.Cut()
	testwait.Until(t, "the relay to log its pull's loss", func() (int, bool) {
		lost := logged(relayPullLost)
		return lost, lost == 1
	})
	proxy.Restore()
	awaitLockUsers(t, locks, sessionID, 2)

	// The second loss: the restart's own consumer call, made with the connection down again,
	// after the restart waited 1.1 s on the relay's clock in line for the lock.
	proxy.Cut()
	testwait.Until(t, "the session-consumer connection to read down through the cut", func() (string, bool) {
		err := sessionConsumerCall(rig, sessionID)
		return fmt.Sprint(err), errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrRequestLostWithConnection)
	})
	fake.Advance(1100 * time.Millisecond)
	unlock := release
	release = nil
	unlock()
	// The restart waits in line already, and the lock's queue is first in, first out (a send on
	// its token channel), so the restart takes the lock before the row takes it back.
	taken := make(chan func(), 1)
	go func() { taken <- locks.lock(sessionID) }()
	testwait.Until(t, "the relay to log its restart's loss", func() (int, bool) {
		lost := logged(relayRestartLost)
		return lost, lost == 1
	})
	release = testwait.Receive(t, "the row to take the session's lock back as the lost restart lets it go", taken)
	backoff := fake.Now().Add(relayRetryFirst)
	proxy.Restore()

	testwait.Until(t, "the relay to arm its retry backoff after its quick second loss, or to restart at once", func() (string, bool) {
		if slices.ContainsFunc(fake.Armed(), backoff.Equal) {
			return "the retry backoff armed", true
		}
		if users := lockUsers(locks, sessionID); users >= 2 {
			t.Fatalf("the relay restarted at once after a second loss in a row that came at once after its restart took the session's lock (it had waited %s in line), want it to wait its %s retry backoff first: %d callers hold or wait for the lock",
				1100*time.Millisecond, relayRetryFirst, users)
		}
		return fmt.Sprintf("armed %v", fake.Armed()), false
	})
}

// sessionConsumerCall reads sessionID's consumer on the listener's own session-consumer
// connection, the one the relay restarts and pulls on: it fails at once while nats.go reconnects
// that connection, and answers once the connection is back.
func sessionConsumerCall(rig *relayRig, sessionID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
	return err
}

// A run whose pull heard the server until at least relayRetryMax after its restart took the lock
// puts the retry backoff back to relayRetryFirst. Three failed RESETs raise the wait to 1, 2 and
// 4 s on the relay's fake clock, leaving an 8 s wait after the fourth restart succeeds. The
// session then receives its held frame, the relay's clock advances past relayRetryMax, and
// deleting the consumer ends the pull. The pull's own clock is the one nothing moves (heldClient),
// as the clock of a pull whose server's heartbeats keep it heard: whenever the relay asks, the
// pull heard the server no time ago, so the run counts to the end of the pull, past relayRetryMax
// after the lock. Its next retry waits relayRetryFirst, not 8 s.
func TestARelayBackoffAfterAHealthyRunStartsAgainFromTheFirst(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_relay_backoff_reset_")
	failed := failResets(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitResetFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed RESET", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitResetFailure(t, failed)
		}
	}
	// The fourth restart RESETs the consumer to the floor it read, and the relay serves the
	// session: the message it was holding comes again, and the session writes it this time.
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	// A healthy run longer than relayRetryMax, then the pull's end.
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
			t.Fatalf("after a healthy run of %s, the relay's retry backoff is %s, want %s: the backoff its failed RESETs doubled was never put back",
				relayRetryMax+time.Second, doubled.Sub(now), relayRetryFirst)
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, first.Equal)
	})
}

// A run whose pull stalls keeps the wait its failed RESETs raised, however long the run lasted:
// a stall is the server's silence for twice the pull's heartbeat, and only what the pull heard of
// the server counts as serving. Three failed RESETs raise the wait to 8 s, as in the row above,
// and the fourth restart's pull delivers the held frame, which the session writes. The pull's next
// request then stands held at a proxy, so the pull hears nothing more while the relay's clock and
// the pull's (bus.WithPullClock) move on by one silence, past the pull's stall and to at least
// relayRetryMax. The pull ends stalled, and the relay's next retry waits 8 s, not relayRetryFirst.
//
// The pull's clock starts decades after the relay's, so a relay that took a moment of the pull's
// clock for one of its own would count a run of decades.
func TestARelayBackoffAfterARunWhosePullStalledKeepsItsDoubledWait(t *testing.T) {
	t.Parallel()
	pulls := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	rig, fake, link := newUnownedRelayRigWithProxiedPullClock(t, pulls)
	rig.relays.setOwned(true)
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, "ses_relay_backoff_stall_")
	failed := failResets(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitResetFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed RESET", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitResetFailure(t, failed)
		}
	}
	// The fourth restart RESETs the consumer to the floor it read, and its pull delivers the
	// message the session was holding again, which the session writes this time.
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	// The row first waits until the pull's next request stands held at the proxy. The request
	// that delivered the frame has ended and the pull has taken what the server sent on it, so
	// the server holds no request of the pull and sends nothing more on its inbox while the clocks
	// move and the relay reads them. The pull then waits with its stall armed on its own clock,
	// which has not moved, so every deadline pending there is that stall. The relay's clock moves
	// first, so the run has lasted the whole silence by the time the pull's move ends it.
	withholdNextSessionPull(t, link, sessionID)
	stall := pulls.AwaitArmed(t, "the restarted pull's stall", 1)[0]
	silence := max(stall.Sub(pulls.Now()), relayRetryMax)
	fake.Advance(silence)
	// The pull's clock moves only while that stall is pending, read and begun under one hold of
	// the fake's lock (SetWhen): a take reads the clock and arms its stall under two holds, so a
	// move between them would leave a stall armed past the move, which nothing fires. The held
	// request keeps the server silent, but a take can still loop once more: receive leaves its
	// wake token behind when the take it signals had already found the expiry queued and
	// returned it.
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
			t.Fatalf("after a run whose pull last heard the server as it started and then stalled, %s on, the relay's retry backoff is %s, want %s: the stall's silence counted as serving and put back the backoff its failed RESETs doubled",
				silence, relayRetryFirst, doubled.Sub(now))
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, doubled.Equal)
	})
}

// A pause between the pull's clock reading and the relay's must not extend the span the server
// was heard. Both clocks advance together at that boundary, after a pull that heard the server
// only as it started has stalled. Its failed RESETs had raised the wait to 8 s; the pause must
// not put that wait back to relayRetryFirst.
func TestARelayRunWhoseClocksMoveBetweenItsTwoReadsKeepsItsDoubledWait(t *testing.T) {
	t.Parallel()
	pulls := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	rig, fake, link := newUnownedRelayRigWithProxiedPullClock(t, pulls)
	var gap struct {
		stall atomic.Int64
		moved atomic.Bool
	}
	rig.relays.clock = clocktest.WithNow(fake, func() time.Time {
		// The pull clock starts in 2026, so zero means that the row has not chosen its stall.
		// Claim the move before advancing: a timer callback may itself read the relay clock.
		if at := gap.stall.Load(); at != 0 && pulls.Now().UnixNano() >= at && gap.moved.CompareAndSwap(false, true) {
			fake.Advance(relayRetryMax)
			pulls.Advance(relayRetryMax)
		}
		return fake.Now()
	})
	rig.relays.setOwned(true)
	sessionID, standIn, held, floor := sessionWithAHeldFrameOn(t, rig, "ses_relay_clock_gap_")
	failed := failResets(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitResetFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed RESET", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitResetFailure(t, failed)
		}
	}
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	// A held replacement request proves the preceding request expired and its statuses were
	// consumed. No server heartbeat can race the fake-clock move after this point.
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

	// Each poll reads the fake's moment after its deadlines: the retry is armed only after the
	// pause's move, so a poll that sees it reads the moved moment. A design that needs no
	// relay-clock reading at exit still owes the same 8 s wait.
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

// newUnownedRelayRigWithProxiedPullClock leaves the binding unowned so the caller can replace
// the relay clock before any run starts. Only the delivery connection uses link; the observer,
// listener's main connection and session stand-in reach the server directly. Its receipt wait is
// longer than the row, so no receipt deadline on the relay's clock ends the pull's wait while the
// row moves that clock.
func newUnownedRelayRigWithProxiedPullClock(t *testing.T, pulls *clocktest.Fake) (*relayRig, *clocktest.Fake, *testnats.Proxy) {
	t.Helper()
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, link.URL(), nil, []bus.ConnectOption{bus.WithPullClock(pulls)})
	rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock, rig.relays.receiptWait = fake, 10*time.Minute
	return rig, fake, link
}

// withholdNextSessionPull holds back the next MSG.NEXT published after the call and waits until
// it stands behind link. Called while a pull request already waits at the server, the held
// request follows that request's terminal status, so its earlier statuses on the inbox have been
// consumed and the server has no waiting request on which to send another heartbeat.
func withholdNextSessionPull(t *testing.T, link *testnats.Proxy, sessionID string) {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	held := link.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, "")
	t.Cleanup(held.Release)
	testwait.Receive(t, "the pull's next request to stand behind its proxy", held.Held())
}

// injectRestartLosses fails the next losses info reads for sessionID's consumer that a relay
// restart makes under the session's lock with ErrRequestLostWithConnection, and reports each such
// read through the returned counter and channel. The restart's fence call
// (bus.SessionConsumers.Fence) reads the consumer before the restart takes its turn
// (sessionRelays.restarts) and the lock, so a read while the relay holds no turn is the fence
// call's and passes untouched.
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
		if consumer != name || len(rig.relays.restarts) == 0 {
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
