package main

// The settle a term's end gives a relay's last frames: the grace, and what the stopped relay
// does with the frames the session has not answered when it runs out. The relay itself is in
// session_relay.go and the receive term it is held to in session_relay_term.go; this and that
// term are the parts of it a take-over's correctness rests on, so each is read on its own.

import (
	"log/slog"
	"time"
)

const (
	// relaySettleGrace is the settle a stopped relay gives its unanswered frames: how long a
	// relay the term's end stopped lets the frames it has had no done or nak for be answered
	// before it gives up on them. What that settle does with them, and what it means for the
	// pod taking the session over, is settleStoppedFrames' doc, the one statement of the rule.
	//
	// 750 ms is one frame's round trip - the session's reply and the relay's ack after it, all
	// the grace has to cover - with room for a loaded box. That round trip is measured and
	// gated by TestAFramesRoundTripIsFarInsideTheRelaysSettleGrace, whose doc holds the
	// measurements and the sizing they support. The grace is a cost as well as a cover: a
	// frame nothing answers delays nothing but its own session, whose later messages the
	// successor sends only after relayFormerSettle anyway, and it is paid on the shutdown path
	// too, where sessionRelays.stop waits for it out of what the receive stop left of the
	// shutdown's 10 s budget, and stops waiting for it, with a warning, once that budget is
	// spent, while the settle itself runs on.
	relaySettleGrace = 750 * time.Millisecond
	// relaySettlePoll is how often a settling relay reads whether the frames it waits for have
	// been answered.
	relaySettlePoll = 10 * time.Millisecond
)

// endFrames ends the frames a run that lost its session left outstanding and hands them back to
// its caller, which returns them to the server with a nak (handOver, release). A run that lost its
// session to the term's clear settles them first and hands back what the settle leaves unanswered
// (settleStoppedFrames, whose doc has that rule); any other loss forgets them at once. The rule
// reads whether the term is cleared (owned: durableReceiver.end, or the standby decision in
// durableReceiver.joinTerm), so the settle holds whenever it is, even while the run's context is
// still live: a run whose own lookup finds the term cleared hands its kept pull over before the
// loop cancels it (relay, wanted), and its frames are owed the settle as much as those of a run the
// clear cancelled.
func (m *sessionRelays) endFrames(run *relayRun) []*relayFrame {
	if !m.owned.Load() {
		return m.settleStoppedFrames(run)
	}
	return m.forget(run)
}

// settleStoppedFrames gives the frames a stopped relay has outstanding - those it has had no
// done or nak for - relaySettleGrace to be answered: the reply subscription and the
// session-consumer connection are both still up, so a session that answers done inside it has
// its message acked here, and the consumer's ack floor moves past that message once nothing
// below it is held. A frame the grace ends without a done is in doubt, a frame the session
// answered received included: received says the client decoded the frame, not that its host
// wrote the message, so nothing says the session took it, and one line names it. The grace runs
// its course past the hand-over bound (sessionRelays.handOverLeft) too: a done is acked whatever
// the bound, since an ack only ever names a message the session holds (onReply), while a nak the
// session sends past the bound is held back and leaves its frame in doubt.
//
// It takes those frames off the run and hands them back, for the run to return to the server
// (sessionRelays.release) inside the bound, each nak only while no other pod may act on the
// session's consumer: the successor is delivered each of them at once rather than after the
// consumer's ack wait. A frame answered done inside the grace left the run at that answer
// (onReply), so it is acked and not among these: no frame is both acked and naked.
// The pod taking over waits relayFormerSettle, which is this grace and a margin, before it
// restarts the consumer, so it pulls only once the grace has ended and what the grace returned is
// waiting for it; a holder taken over by force - killed, its node lost, its record expired -
// settles nothing and is not waited for, unless the lease record also names a former holder that
// released the lease, which is waited for all the same however long before the take it released:
// each former_boots entry stays leaseFormerBootAge (70 s) from the take that replaced it
// (FormerSettleWait). A holder that lives on past its loss deadline, cut off from its lease, is
// taken over by force too: it acks what the session answers done within its grace, and returns
// nothing, its bound having run out. The successor then sends again every frame above its ack
// floor, the one in doubt and any the session answered done above a frame still held, each under
// its own event id; see cmd/listener/README.md, "When a session can see a message twice".
func (m *sessionRelays) settleStoppedFrames(run *relayRun) []*relayFrame {
	deadline := time.Now().Add(relaySettleGrace)
	for m.outstanding(run) > 0 && time.Now().Before(deadline) {
		time.Sleep(relaySettlePoll)
	}
	inDoubt := m.forget(run)
	for _, frame := range inDoubt {
		item := frame.envelope()
		m.logger.DeliveryLog(slog.LevelWarn, relayFrameInDoubtLine, run.sessionID, item.Topic, item.EventID, "retrying",
			slog.String("subject", frame.subject), slog.Uint64("stream_seq", frame.streamSeq))
	}
	return inDoubt
}

// relayFrameInDoubtLine is the line settleStoppedFrames logs for each frame a term's end leaves
// without a done; the row
// TestTwoPodsARelayedFrameHeldPastTheStoppingRelaysSettleBoundIsRepeatedAtMostOnceWithItsId
// reads it.
const relayFrameInDoubtLine = "session relay left a frame in doubt: its settle bound ended with the session's reply still out"
