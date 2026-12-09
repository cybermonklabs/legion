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
// and the fourth restart's pull delivers the held frame, which the session writes. The pull then
// hears nothing more on its clock: the relay's clock and the pull's (bus.WithPullClock) move on by
// one silence, past the pull's stall and to at least relayRetryMax. The pull ends stalled, and the
// relay's next retry waits 8 s, not relayRetryFirst.
//
// The pull's clock starts decades after the relay's, so a relay that took a moment of the pull's
// clock for one of its own would count a run of decades.
func TestARelayBackoffAfterARunWhosePullStalledKeepsItsDoubledWait(t *testing.T) {
	t.Parallel()
	pulls := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	rig, fake := relayRigWithAPullClock(t, pulls)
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

	// The pull waits for the server with its stall armed on its own clock, which has not moved,
	// so every deadline pending there is that stall, and a take that arms it again before the move
	// arms the same deadline. The relay's clock moves first, so the run has lasted the whole
	// silence by the time the pull's move ends it.
	stall := pulls.AwaitArmed(t, "the restarted pull's stall", 1)[0]
	silence := max(stall.Sub(pulls.Now()), relayRetryMax)
	fake.Advance(silence)
	// The pull's clock moves only while that stall is pending, read and begun under one hold of
	// the fake's lock (SetWhen). A take reads the clock and arms its stall under two holds, so a
	// move between them would leave a stall armed past the move, which nothing fires. A take woken
	// before the move, by a heartbeat or an expiry the server sent, has the stall unarmed for a
	// moment, and the wait asks again until it is armed.
	//
	// What stays open is a server message the pull takes after the move: one taken before the
	// take reads the clock again marks the pull heard at the moved moment, so it arms a new stall
	// and the row fails at the give-up of the wait for the retry below, naming that wait; one taken
	// after the stall and before the relay reads HeardServer counts the run to the moved moment,
	// and the row fails at its backoff check. The server sends a heartbeat for each 15 s of wall
	// time the pull's request waits with nothing to deliver and expires that request after 30 s,
	// and the row reaches the move about a second after the request, so either needs the machine
	// to hold the row for most of 15 s and the message to land in the moments between the move and
	// those reads.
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

// relayRigWithAPullClock is newRelayRigOnFakeClock whose session-consumer connection runs each
// pull's stall on pulls (bus.WithPullClock), a fake the row moves, in place of the one nothing
// moves (heldClient). Its receipt wait is longer than the row, so no receipt deadline on the
// relay's clock ends a pull's wait while the row moves that clock, and the pull's stall stays
// armed for the row's move of pulls. It returns the rig and the relay's fake clock.
func relayRigWithAPullClock(t *testing.T, pulls *clocktest.Fake) (*relayRig, *clocktest.Fake) {
	t.Helper()
	url := testnats.URL(t)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, []bus.ConnectOption{bus.WithPullClock(pulls)})
	rig := relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil)
	fake := clocktest.New(time.Unix(0, 0))
	// Set before gaining the binding, which starts the first relay.
	rig.relays.clock, rig.relays.receiptWait = fake, 10*time.Minute
	rig.relays.setOwned(true)
	return rig, fake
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

	// The relay-clock reading injects its pause before arming the retry. Read the underlying
	// fake's moment only after a deadline appears, so this check cannot sample it before that
	// move. A design that needs no relay-clock reading at exit still owes the same 8 s wait.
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
// listener's main connection and session stand-in reach the server directly.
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

// withholdNextSessionPull waits until the request following the server's terminal status has
// been sent but not received by the server. Earlier statuses on that inbox have been consumed,
// and the server has no waiting request on which to send another heartbeat.
func withholdNextSessionPull(t *testing.T, link *testnats.Proxy, sessionID string) {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	held := link.Withhold("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, "")
	t.Cleanup(held.Release)
	testwait.Receive(t, "the pull's next request to stand behind its proxy", held.Held())
}
