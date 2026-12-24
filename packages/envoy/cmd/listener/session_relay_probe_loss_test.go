package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayProbeUnreadPrefix begins the WARN line a probe writes when a read of whether the delivery
// of its paused frame still stands fails without an answer (sessionRelays.probeIncarnationMatches).
const relayProbeUnreadPrefix = "session relay could not read whether the delivery of the frame it paused on still stands"

// probeLossSubject is the subject of a read of one stored message of the notification stream: the
// read probeIncarnationMatches makes at its frame's sequence.
const probeLossSubject = "$JS.API.STREAM.MSG.GET." + bus.Stream

// A paused relay's read of the stored message at its frame's sequence (a STREAM.MSG.GET on the
// listener's main connection, bounded on that connection) that reached the server, and whose
// answer the drop of the connection then cut off, answers that nothing is known (probeUnknown): it
// logs one WARN naming the read and the loss while the connection is still down, and leaves the
// frame it paused on unanswered. The row probeNATS is the probe at the pause's end: it sends
// nothing, keeps the consumer with its ack floor below the paused frame, and pauses again to the
// next rung of the backoff; once the connection is back, the next probe reads again and sends the
// paused frame to the session. The row settleProbeBeforeRewind is the read the relay makes before
// it answers the consumer with the session's done to the probe's frame: it sends the consumer no
// ack, so the restart at the ack floor that follows, once the connection is back, sends the frame
// to the session again.
//
// The main connection goes through a hold (testnats.ReplyHold) that withholds the answer to the
// read, then cuts every link and refuses every reconnect until the row restores it; the
// session-consumer connection goes straight to the server, so the read of the consumer is answered.
// The relay runs on a fake clock the row moves, so the probe runs only at the row's move to the
// first pause's end, and no relay bound ends the read before the cut.
//
// The negative control is the stored message read through nats.go with no bound on its connection:
// the read then waits through the drop for an answer the server sent before it, and each row gives
// up waiting for what the relay does after the read.
func TestASilentSessionProbeLostWithItsConnectionPausesTheRelay(t *testing.T) {
	t.Parallel()
	t.Run("probeNATS", func(t *testing.T) {
		p := pausedBeforeProbeLoss(t, "ses_probe_message_lost")
		before := p.rig.sessionConsumer(t, p.sessionID)
		held := p.hold.Hold(probeLossSubject)
		p.fake.Set(p.backoff)
		testwait.Receive(t, "the hold to withhold the answer to the probe's read of the stored message", held.Withheld())
		p.hold.Cut()
		next := p.backoff.Add(2 * relayPauseFirst)
		receipt := p.backoff.Add(relayReceiptWait)
		p.fake.AwaitArmedWhere(t, "the next pause backoff, or the receipt wait of a frame the probe sent", func(armed []time.Time) bool {
			return slices.ContainsFunc(armed, next.Equal) || slices.ContainsFunc(armed, receipt.Equal)
		})
		if p.client.Connection().IsConnected() {
			t.Fatal("the probe paused again only once the main connection was back, want it paused while the connection was down")
		}
		requireRelayStillPaused(t, p.fake, next, p.silent)
		p.requireLossLogged(t)
		after := p.rig.sessionConsumer(t, p.sessionID)
		requireSameConsumer(t, "a probe whose read of the stored message was lost", before, after)
		if after.AckFloor.Stream != p.e0Seq {
			t.Fatalf("the consumer's ack floor is %d after the probe whose read was lost, want %d: the paused frame unanswered", after.AckFloor.Stream, p.e0Seq)
		}
		requireRewinds(t, p.rig, p.sessionID)

		p.restore(t)
		p.fake.Set(next)
		requireFrames(t, p.silent.receive(t, 1), p.e1)
		requireRewinds(t, p.rig, p.sessionID)
		p.requireLossLogged(t)
	})
	t.Run("settleProbeBeforeRewind", func(t *testing.T) {
		p := pausedBeforeProbeLoss(t, "ses_probe_settle_lost")
		p.fake.Set(p.backoff)
		probe := p.silent.receive(t, 1)
		requireFrames(t, probe, p.e1)
		held := p.hold.Hold(probeLossSubject)
		p.silent.reply(probe[0], bus.RelayReplyDone)
		testwait.Receive(t, "the hold to withhold the answer to the settle's read of the stored message", held.Withheld())
		p.hold.Cut()
		testwait.Until(t, "the relay to log the read it could not make (the last read is the lines it logged)", func() ([]map[string]any, bool) {
			lines := edgeSessionLogLines(p.rig.harness.logs.String(), "WARN", relayProbeUnreadPrefix, p.sessionID)
			return lines, len(lines) > 0
		})
		if p.client.Connection().IsConnected() {
			t.Fatal("the settle logged the read it could not make only once the main connection was back, want it while the connection was down")
		}
		p.requireLossLogged(t)
		requireRewinds(t, p.rig, p.sessionID, relayRewindReply.String())

		p.restore(t)
		requireFrames(t, p.silent.receive(t, 1), p.e1)
		p.requireLossLogged(t)
	})
}

// probeLoss is a relay rig whose listener's main connection goes through hold, with sessionID's
// relay, on fake, paused on e1, which its silent session left unanswered above e0, answered and
// acked at e0Seq; the first pause's end, backoff, is armed on fake.
type probeLoss struct {
	rig       *relayRig
	fake      *clocktest.Fake
	hold      *testnats.ReplyHold
	client    *bus.Client
	silent    *sessionStandIn
	sessionID string
	e1        contracts.Envelope
	e0Seq     uint64
	backoff   time.Time
}

func pausedBeforeProbeLoss(t *testing.T, sessionID string) *probeLoss {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client := relayRigClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	rig := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	holdRouteBounds(rig.deps)
	rig.relays.setOwned(true)

	agent := contracts.LegacyAgentSubject(sessionID)
	silent := startSessionStandIn(t, url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	e0, e0Seq := rig.storeEvent(t, agent)
	requireFrames(t, silent.receive(t, 1), e0)
	awaitAcked(t, rig.consumers, sessionID, e0Seq)
	silent.silent.Store(true)
	e1, _ := rig.storeEvent(t, agent)
	requireFrames(t, silent.receive(t, 1), e1)
	awaitSessionConsumerStored(t, testnats.Connect(t, url), sessionID)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the first pause backoff", backoff)
	return &probeLoss{rig: rig, fake: fake, hold: hold, client: client, silent: silent, sessionID: sessionID, e1: e1, e0Seq: e0Seq, backoff: backoff}
}

// requireLossLogged fails the test unless the relay logged one WARN, in all, that it could not
// read whether the paused frame's delivery stands, naming the read of the stored message and the
// loss.
func (p *probeLoss) requireLossLogged(t *testing.T) {
	t.Helper()
	logs := p.rig.harness.logs.String()
	unread := edgeSessionLogLines(logs, "WARN", relayProbeUnreadPrefix, p.sessionID)
	if len(unread) != 1 || unread[0]["read"] != "message" || !strings.Contains(fmt.Sprint(unread[0]["error"]), bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the relay logged %v, want one WARN %q with read message naming %q:\n%s", unread, relayProbeUnreadPrefix, bus.ErrRequestLostWithConnection, logs)
	}
}

// restore lets the main connection back and waits for it.
func (p *probeLoss) restore(t *testing.T) {
	t.Helper()
	p.hold.Restore()
	testwait.Until(t, "the listener's main connection to reconnect", func() (string, bool) {
		return p.client.Connection().Status().String(), p.client.Connection().IsConnected()
	})
}
