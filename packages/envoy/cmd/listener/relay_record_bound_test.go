package main

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

type unfinishedRig struct {
	*outcomeRig
	session             *sessionStandIn
	sessionID, receiver string
	opener              contracts.Envelope
	openerSeq           uint64
	answered            []relayedFrame
}

func newUnfinishedRig(t *testing.T, edge bool, credit int) *unfinishedRig {
	t.Helper()
	user := newSessionUser(t, "ses_record_bound_")
	rig, answers := newGrantedOutcomeRig(t, user, edge)
	rig.relays.delivery.consumers.SetMaxAckPending(credit)
	rig.relays.receiptWait, rig.relays.nakDelay = time.Hour, 20*time.Millisecond
	rig.relays.setOwned(endlessTerm())
	return newUnfinishedSession(t, rig, answers, user.id)
}

func newUnfinishedSession(t *testing.T, rig *outcomeRig, conn *natsgo.Conn, sessionID string) *unfinishedRig {
	t.Helper()
	r := &unfinishedRig{outcomeRig: rig, session: startSessionStandInOn(t, conn, sessionID, nil), sessionID: sessionID, receiver: uuid.NewString()}
	r.registerAgain(t)
	r.awaitStarted(t, sessionID)
	received := seriesValue(t, rig.met, receivedOutcome)
	r.opener, r.openerSeq = r.store(t)
	r.answersOpener(t)
	awaitCounts(t, rig.met, outcomeCounts{receivedOutcome: received + 1})
	return r
}

// answersOpener takes the session's first message, which each of its relay runs sends first, and
// leaves it open. A run sends the messages behind it only once the session answered one of the run.
func (r *unfinishedRig) answersOpener(t *testing.T) {
	t.Helper()
	r.session.reply(r.session.next(t, r.opener), bus.RelayReplyReceived)
}

func (r *unfinishedRig) registerAgain(t *testing.T) {
	t.Helper()
	r.subscribe(t, consumerRegistration(r.sessionID, bus.FirstHandlingEpochPrefix+r.receiver+"."+uuid.NewString()))
}

// sendsAllAgain has the relay restart while another pull request waits and a message is unconfirmed,
// which makes the consumer again: the server then delivers the acknowledged messages above the ack
// floor again too. First it takes the session's done answers out of the delivery ledger, as the ledger
// lets them go once they are older than its delivered window, so that the copies reach the relay and the
// session. It answers the first count frames that the session then receives after its opener.
func (r *unfinishedRig) sendsAllAgain(t *testing.T, count int) []relayedFrame {
	t.Helper()
	forgetAnswers(t, r.relayRig, r.sessionID, r.answered...)
	r.answered = nil
	found := sessionConsumerInfo(t, r.harness.client, r.sessionID).Created
	leavePullWaiting(t, r.harness.client.Conn, r.sessionID)
	r.registerAgain(t)
	r.answersOpener(t)
	requireMadeAgain(t, r.harness.client, r.sessionID, "the relay's restart", found, true)
	return r.session.receive(t, count)
}

func (r *unfinishedRig) store(t *testing.T) (contracts.Envelope, uint64) {
	t.Helper()
	return storeAs(t, r.relayRig, r.sessionID, "record-")
}

func (r *unfinishedRig) storeOwed(t *testing.T, role, key string) (item contracts.Envelope, seq uint64, receipt string) {
	t.Helper()
	item, header, receipt := owedFrame(role, receiptDaemon, r.sessionID, key, true)
	return item, storeOwed(t, r.relayRig, r.sessionID, item, header), receipt
}

func (r *unfinishedRig) done(frame relayedFrame) {
	r.session.reply(frame, bus.RelayReplyDone)
	r.answered = append(r.answered, frame)
}

type leftOpen struct {
	client, unnaked relayedFrame
	settle          func()
}

func (r *unfinishedRig) leaveOpenAtAnEdge(t *testing.T, _, items []contracts.Envelope) *leftOpen {
	t.Helper()
	withheldThenReceived := func(frame relayedFrame) {
		r.session.replyMarked(t, frame, bus.RelayReplyDone, map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: withheldProjectNotHeld})
		r.session.reply(frame, bus.RelayReplyReceived)
	}
	first := r.session.next(t, items[0])
	r.session.reply(first, bus.RelayReplyReceived)
	for _, item := range items[1:] {
		withheldThenReceived(r.session.next(t, item))
	}
	left := &leftOpen{client: first, unnaked: first}
	left.settle = func() {
		t.Helper()
		r.session.reply(first, bus.RelayReplyNak)
		again := r.session.next(t, items[0])
		withheldThenReceived(again)
		left.client, left.unnaked = again, again
	}
	return left
}

func (r *unfinishedRig) leaveOpenPlainly(t *testing.T, before, items []contracts.Envelope) *leftOpen {
	t.Helper()
	received := seriesValue(t, r.met, receivedOutcome)
	frames, again := make([]relayedFrame, len(items)), make([]relayedFrame, len(items))
	for i, item := range items {
		frames[i] = r.session.next(t, item)
		r.session.reply(frames[i], bus.RelayReplyReceived)
	}
	awaitCounts(t, r.met, outcomeCounts{receivedOutcome: received + float64(len(items))})
	requireFrames(t, r.sendsAllAgain(t, len(before)), before...)
	for i, item := range items {
		again[i] = r.session.next(t, item)
		r.session.reply(again[i], bus.RelayReplyReceived)
		r.session.reply(frames[i], bus.RelayReplyNak)
		r.session.reply(frames[i], bus.RelayReplyReceived)
	}
	for _, frame := range again[1:] {
		r.done(frame)
	}
	return &leftOpen{client: frames[0], unnaked: again[0], settle: func() {
		t.Helper()
		third := r.sendsAllAgain(t, len(before)+len(items))
		requireFrames(t, third, append(slices.Clone(before), items...)...)
		r.session.reply(third[len(before)], bus.RelayReplyReceived)
		r.session.reply(frames[0], bus.RelayReplyNak)
		r.session.reply(frames[0], bus.RelayReplyReceived)
		r.done(third[len(before)])
	}}
}

func (r *unfinishedRig) requireNoForgottenToken(t *testing.T, seqs []uint64) {
	t.Helper()
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for name, token := range r.relays.forgotten {
		if token.sessionID == r.sessionID && token.identity != nil && slices.Contains(seqs, token.identity.key.seq) {
			t.Errorf("the relay keeps the reply token %s of the message at %d, which left the record", name, token.identity.key.seq)
		}
	}
}

// requireTransportLimits shows that a full history lifts neither limit on the messages that the
// session has not acknowledged. The consumer, made again under a cap of relayEdgeInFlight, delivers
// that many, the opener among them, and one more for each acknowledgement. The oldest unanswered one,
// protected, then pauses the relay: an acknowledgement brings no frame, and the first after the backoff
// is that message again, which the session finishes. The two messages after it left the history, so they
// count nothing.
func (r *unfinishedRig) requireTransportLimits(t *testing.T, protected contracts.Envelope, items []contracts.Envelope) {
	t.Helper()
	r.relays.delivery.consumers.SetMaxAckPending(relayEdgeInFlight)
	frames := r.sendsAllAgain(t, relayEdgeInFlight-1)
	requireFrames(t, frames, append([]contracts.Envelope{protected}, items[:relayEdgeInFlight-2]...)...)
	finish := func(frame relayedFrame) {
		r.session.reply(frame, bus.RelayReplyReceived)
		r.session.reply(frame, bus.RelayReplyDone)
	}
	info := sessionConsumerInfo(t, r.harness.client, r.sessionID)
	if left := uint64(2 + len(items) + 1 - relayEdgeInFlight); info.Config.MaxAckPending != relayEdgeInFlight || info.NumAckPending != relayEdgeInFlight || info.NumPending != left {
		t.Fatalf("with %d frames out the server holds %d messages back under a cap of %d and counts %d unacknowledged, want %d under a cap of %d",
			1+len(frames), info.NumPending, info.Config.MaxAckPending, info.NumAckPending, left, relayEdgeInFlight)
	}
	finish(frames[1])
	r.session.next(t, items[relayEdgeInFlight-2])

	due := r.fake.Now().Add(r.relays.receiptWait)
	backoff := due.Add(relayPauseFirst)
	r.fake.AwaitArmedCountAt(t, "the receipt waits of both sessions", due, 2)
	r.fake.Set(due)
	r.fake.AwaitArmedCountAt(t, "the pauses of both sessions", backoff, 2)
	finish(frames[2])
	r.fake.Set(backoff)
	r.session.reply(r.session.next(t, protected), bus.RelayReplyDone)
}

func (r *unfinishedRig) requireReceiptIDs(t *testing.T, want ...string) {
	t.Helper()
	var ids []string
	for _, receipt := range reportsOn(t, r.harness.client, receiptReports) {
		ids = append(ids, receipt.DedupeKey)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("the daemon holds the role receipts %q, want %q", ids, want)
	}
}

func TestTheRecordKeepsAFixedNumberOfUnfinishedMessagesAndHoldsNoMailBack(t *testing.T) {
	t.Parallel()
	const kept = 1024
	for _, listener := range []struct {
		name      string
		edge      bool
		credit    int
		leaveOpen func(*unfinishedRig, *testing.T, []contracts.Envelope, []contracts.Envelope) *leftOpen
	}{
		{"an edge on its grant", true, relayEdgeInFlight, (*unfinishedRig).leaveOpenAtAnEdge},
		{"a session on its own grant", false, 2 * kept, (*unfinishedRig).leaveOpenPlainly},
	} {
		t.Run(listener.name, func(t *testing.T) {
			t.Parallel()
			r := newUnfinishedRig(t, listener.edge, listener.credit)

			other := newUnfinishedSession(t, r.outcomeRig, testnats.Connect(t, r.url), "ses_record_bound_other")
			otherUnanswered, _ := other.store(t)
			other.session.next(t, otherUnanswered)
			otherItem, otherSeq, otherReceipt := other.storeOwed(t, "record-other", "legion-outbox:50")
			otherLeft := listener.leaveOpen(other, t, []contracts.Envelope{otherUnanswered}, []contracts.Envelope{otherItem})
			otherLeft.settle()
			otherKeeps := func(view relayView) bool { return slices.Equal(view.kept, []uint64{otherSeq}) }
			other.awaitRelay(t, other.sessionID, "keep its one unfinished message", otherKeeps)

			unanswered, unansweredSeq := r.store(t)
			r.session.next(t, unanswered)
			items, seqs := make([]contracts.Envelope, kept+1), make([]uint64, kept+1)
			items[0], seqs[0], _ = r.storeOwed(t, "record-lowest", "legion-outbox:51")
			for i := 1; i < kept; i++ {
				items[i], seqs[i] = r.store(t)
			}
			items[kept], seqs[kept], _ = r.storeOwed(t, "record-highest", "legion-outbox:52")
			before := []contracts.Envelope{unanswered}
			lowest := listener.leaveOpen(r, t, before, items)
			r.awaitRelay(t, r.sessionID, "keep the 1024 messages above the lowest, which it has not acknowledged", func(view relayView) bool {
				return slices.Equal(view.kept, seqs[1:]) && slices.Equal(view.identities, []uint64{r.openerSeq, unansweredSeq, seqs[0]})
			})
			requireCounts(t, r.met, outcomeCounts{historyEvictedMetric: 0})
			lowest.settle()
			r.awaitRelay(t, r.sessionID, "forget the lowest at its acknowledgement", func(view relayView) bool {
				return slices.Equal(view.kept, seqs[1:]) && slices.Equal(view.identities, []uint64{r.openerSeq, unansweredSeq})
			})
			r.requireNoForgottenToken(t, seqs[:1])
			requireCounts(t, r.met, outcomeCounts{historyEvictedMetric: 1})

			const role, key = "record-newest", "legion-outbox:53"
			newest, newestSeq, receipt := r.storeOwed(t, role, key)
			newestLeft := listener.leaveOpen(r, t, append(before, items...), []contracts.Envelope{newest})
			newestLeft.settle()
			r.awaitRelay(t, r.sessionID, "keep the newest message and forget the lowest left", func(view relayView) bool {
				return slices.Equal(view.kept, append(slices.Clone(seqs[2:]), newestSeq))
			})
			r.requireNoForgottenToken(t, seqs[:2])
			requireCounts(t, r.met, outcomeCounts{
				receivedOutcome: kept + 5, handoverReceiptsMetric: 0, doneOutcome: 0, openReceiptsMetric: kept + 5, historyEvictedMetric: 2,
			})

			otherNext, _ := other.store(t)
			other.session.reply(other.session.next(t, otherNext), bus.RelayReplyDone)
			awaitCounts(t, r.met, outcomeCounts{receivedOutcome: kept + 6, doneOutcome: 1, openReceiptsMetric: kept + 5})

			full := append(slices.Clone(seqs[2:]), newestSeq)
			r.requireTransportLimits(t, unanswered, items)
			completed := r.awaitRelay(t, r.sessionID, "complete and drop the message it had not acknowledged", func(view relayView) bool {
				return !slices.Contains(view.identities, unansweredSeq) && !slices.Contains(view.kept, unansweredSeq)
			})
			if !slices.Equal(completed.kept, full) {
				t.Errorf("after the copies sent again the record keeps %v, want what it kept before them, %v", completed.kept, full)
			}
			requireCounts(t, r.met, outcomeCounts{
				receivedOutcome: kept + 6, handoverReceiptsMetric: 1, doneOutcome: 2, openReceiptsMetric: kept + 5, openReceiptsTotalMetric: 0, historyEvictedMetric: 2,
			})

			naks := seriesValue(t, r.met, nakOutcome)
			r.session.reply(lowest.client, bus.RelayReplyReceived)
			r.session.reply(lowest.unnaked, bus.RelayReplyNak)
			r.session.reply(lowest.client, bus.RelayReplyDone)
			r.session.reply(newestLeft.client, bus.RelayReplyDone)
			r.awaitRelay(t, r.sessionID, "drop the message its client finished", func(view relayView) bool {
				return slices.Equal(view.kept, seqs[2:])
			})
			requireCounts(t, r.met, outcomeCounts{receivedOutcome: kept + 6, nakOutcome: naks, doneOutcome: 3, openReceiptsMetric: kept + 4})
			requireReceipt(t, r.relayRig, newest, receipt, key, r.sessionID, role)

			other.awaitRelay(t, other.sessionID, "still keep its one unfinished message", otherKeeps)
			other.session.reply(otherLeft.client, bus.RelayReplyDone)
			other.awaitRelay(t, other.sessionID, "drop the message its client finished", func(view relayView) bool { return len(view.kept) == 0 })
			awaitCounts(t, r.met, outcomeCounts{receivedOutcome: kept + 6, doneOutcome: 4, openReceiptsMetric: kept + 3})
			r.requireReceiptIDs(t, receipt, otherReceipt)
			r.relays.clearOwned(nil)
			awaitCounts(t, r.met, outcomeCounts{openReceiptsTotalMetric: kept + 3, openReceiptsMetric: 0, historyEvictedMetric: 2})
		})
	}
}
