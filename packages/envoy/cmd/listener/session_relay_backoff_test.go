package main

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run whose pull heard the server until at least relayRetryMax after its restart took the lock
// puts the retry backoff back to relayRetryFirst. Three failed creates raise the wait to 1, 2 and
// 4 s on the relay's fake clock, leaving an 8 s wait after the fourth restart succeeds. The
// session then receives its held frame, the relay's clock advances past relayRetryMax, and
// deleting the consumer ends the pull. The pull's own clock is the one nothing moves (heldClient),
// as the clock of a pull whose server's heartbeats keep it heard: whenever the relay asks, the
// pull heard the server no time ago, so the run counts to the end of the pull, past relayRetryMax
// after the lock. Its next retry waits relayRetryFirst, not 8 s.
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

// A run whose pull stalls keeps the wait its failed creates raised, however long the run lasted:
// a stall is the server's silence for twice the pull's heartbeat, and only what the pull heard of
// the server counts as serving. Three failed creates raise the wait to 8 s, as in the row above,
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
	// The fourth restart creates the consumer at the floor it read, and its pull delivers the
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
			t.Fatalf("after a run whose pull last heard the server as it started and then stalled, %s on, the relay's retry backoff is %s, want %s: the stall's silence counted as serving and put back the backoff its failed creates doubled",
				silence, relayRetryFirst, doubled.Sub(now))
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, doubled.Equal)
	})
}

// A pause between the pull's clock reading and the relay's must not extend the span the server
// was heard. Both clocks advance together at that boundary, after a pull that heard the server
// only as it started has stalled. Its failed creates had raised the wait to 8 s; the pause must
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
