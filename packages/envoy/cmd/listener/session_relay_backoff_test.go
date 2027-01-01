package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	relayRestartLost = "session relay lost its NATS connection to restart the session's consumer; it restarts at the ack floor once the connection is back"
	relayPullLost    = "session relay lost its NATS connection to pull the session's consumer; it restarts at the ack floor once the connection is back"
)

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
	consumerRig := newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, []bus.ConnectOption{bus.WithPromptReconnect()})
	sessionID := "ses_relay_quick_loss_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	consumerRig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig := startUnownedRelayRig(t, consumerRig, url, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.setOwned(endlessTerm())
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), first)
	awaitAcked(t, rig.consumers, sessionID, firstSeq)
	testwait.Until(t, "the relay's full request to wait at the server", func() (int, bool) {
		info := rig.sessionConsumer(t, sessionID)
		return info.NumWaiting, info.NumWaiting == 1
	})

	locks := &rig.deps.consumers.locks
	release := locks.lock(sessionID)
	t.Cleanup(func() {
		if release != nil {
			release()
		}
	})
	logged := func(line string) int {
		return len(linesIn(rig.harness.logs.String(), line, map[string]any{"session_id": sessionID}))
	}

	proxy.Cut()
	testwait.Until(t, "the relay to log its pull's loss", func() (int, bool) {
		lost := logged(relayPullLost)
		return lost, lost == 1
	})
	proxy.Restore()
	awaitLockUsers(t, locks, sessionID, 2)

	proxy.Cut()
	testwait.Until(t, "the session-consumer connection to read down through the cut", func() (string, bool) {
		err := sessionConsumerCall(rig, sessionID)
		return fmt.Sprint(err), errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrRequestLostWithConnection)
	})
	fake.Advance(1100 * time.Millisecond)
	unlock := release
	release = nil
	unlock()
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

func sessionConsumerCall(rig *relayRig, sessionID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := rig.deps.consumers.consumers.Info(ctx, sessionID)
	return err
}

func newUnownedRelayRigWithProxiedPullClock(t *testing.T, pulls *clocktest.Fake) (*relayRig, *clocktest.Fake, *testnats.Proxy) {
	t.Helper()
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, link.URL(), nil, []bus.ConnectOption{bus.WithPullClock(pulls), bus.WithPullExpires(pacedPullExpires)})
	rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock, rig.relays.receiptWait = fake, 10*time.Minute
	return rig, fake, link
}

func withholdNextSessionPull(t *testing.T, link *testnats.Proxy, sessionID string) {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	held := link.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, "")
	t.Cleanup(held.Release)
	testwait.Receive(t, "the pull's next request to stand behind its proxy", held.Held())
}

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
