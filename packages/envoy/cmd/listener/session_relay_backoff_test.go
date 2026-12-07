package main

// Rows for the relay's backoff of a quick second loss and its reset after a healthy run
// (sessionRelays.relay), carried from #4278's session_relay_backoff_test.go onto main's relay. They
// decide by counted events and read no clock to pass: the relay's clock is a fake the row moves
// itself, and each retry wait the relay asks for is a timer armed on that fake, which the row reads
// (clocktest.Fake.Armed) and never waits out. A row that fails ends at the shared give-up, or at a
// restart that no backoff would allow.

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// M4 (INFRA-8447, t-callers): a relay whose second loss in a row comes within relayRetryFirst of
// the time its restart took the session's lock, with no frame sent since, waits out the retry
// backoff once the connection is back rather than restarting at once, and the time that restart
// waited in line for the session's lock is no part of how quickly it was lost (relayRun.lockedAt).
// The session-consumer connection goes through a proxy the row cuts. The first loss is the pull's:
// the relay waits for the connection holding nothing, and once it is back restarts at once, which
// takes the session's lock the row holds. While that restart waits in line the row cuts the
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

// M4 (INFRA-8447, t-callers): a run that served the session for at least relayRetryMax since its
// restart took the lock puts the relay's retry backoff back to relayRetryFirst, so a relay that met
// failures once does not carry the doubled backoff for the rest of its life. Three failed creates
// raise the run's retry wait to 1, 2 and 4 s, each on the relay's fake clock, which the row moves
// to each wait's end, so the wait standing once the fourth restart lands is 8 s. The relay serves
// the session, the row moves the clock past relayRetryMax and deletes the session's consumer under
// the pull, which ends it (bus.ErrSessionConsumerNotFound) and has the relay wait its retry backoff:
// relayRetryFirst after the healthy run.
//
// The control is the relay without that reset: the wait armed is 8 s.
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
	// The fourth restart creates the consumer at the floor it read, and the relay serves the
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
			t.Fatalf("after a healthy run of %s, the relay's retry backoff is %s, want %s: the backoff its failed creates doubled was never put back",
				relayRetryMax+time.Second, doubled.Sub(now), relayRetryFirst)
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, first.Equal)
	})
}
