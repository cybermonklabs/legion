package claudebridge

import (
	"errors"
	"time"
)

const receiptHandoff = "handoff"

const receiptHandoffRefused = "handoff_refused"

type handoffWait struct {
	attempt JournalAttempt
	sent    map[*receiptsWatch]bool
	asked   time.Time
}

func (b *bridge) awaitsHandoff() bool {
	if len(b.queue) == 0 || !b.queue[0].handoffRecord {
		return false
	}
	_, recorded := b.recordedHandoffs[JournalAttempt{ID: b.queue[0].id, UUID: b.queue[0].uuid}]
	return !recorded
}

func (b *bridge) askHandoff() {
	if !b.awaitsHandoff() || !b.sendableBeforeHandoff() {
		return
	}
	a := JournalAttempt{ID: b.queue[0].id, UUID: b.queue[0].uuid}
	if w := b.handingOff; w == nil || w.attempt != a {
		b.handingOff = &handoffWait{attempt: a, sent: make(map[*receiptsWatch]bool), asked: b.cfg.clock().Now()}
		b.log.Printf("Envoy delivery %s goes to Claude Code once its client records its handoff in Dispatch", a.ID)
	}
	b.announceHandoff()
}

func (b *bridge) announceHandoff() {
	w := b.handingOff
	if w == nil {
		return
	}
	if !b.awaitsHandoff() || w.attempt != (JournalAttempt{ID: b.queue[0].id, UUID: b.queue[0].uuid}) {
		b.handingOff = nil
		return
	}
	line := receiptLine{Kind: receiptHandoff, ID: w.attempt.ID, UUID: w.attempt.UUID}
	for c := range b.receiptConns {
		if c.handoff && !w.sent[c] && b.sendReceipt(c, line) {
			w.sent[c] = true
		}
	}
}

func (b *bridge) handoffAcked(a receiptAck) {
	attempt := JournalAttempt{ID: a.ID, UUID: a.UUID}
	if b.recordedHandoffs == nil {
		b.recordedHandoffs = make(map[JournalAttempt]struct{})
	}
	b.recordedHandoffs[attempt] = struct{}{}
	if w := b.handingOff; w != nil && w.attempt == attempt {
		b.handingOff = nil
		b.log.Printf("the handoff of Envoy delivery %s is recorded in Dispatch %v after the bridge asked: it goes to Claude Code in its order", a.ID, b.cfg.clock().Now().Sub(w.asked))
	}
	b.startQueued()
}

var errHandoffRefused = errors.New("Dispatch refused this Send's handoff record for good, as its client reported; the Legion bridge never hands this line to Claude Code, and this refusal claims no take and no write")

func (b *bridge) handoffRefused(a receiptAck) {
	attempt := JournalAttempt{ID: a.ID, UUID: a.UUID}
	if w := b.handingOff; a.Count != 0 || w == nil || w.attempt != attempt || !b.awaitsHandoff() || (JournalAttempt{ID: b.queue[0].id, UUID: b.queue[0].uuid}) != attempt {
		b.log.Printf("ignoring an ack of handoff_refused of Envoy delivery %s, attempt %s: the bridge waits for no handoff record of that attempt, or the ack carries a count", a.ID, a.UUID)
		return
	}
	d := b.queue[0]
	b.queue[0] = delivery{}
	b.queue = b.queue[1:]
	b.handingOff = nil
	b.log.Printf("Envoy delivery %s is refused: its client reports that Dispatch refused its handoff record for good, so it never goes to Claude Code, and the lines behind it go on", d.id)
	b.refuseHandoff(d)
	b.startQueued()
}

func (b *bridge) refuseHandoff(d delivery) {
	b.retireHeld(d)
	refuse := func(w delivery) {
		b.refusedLine(w, false)
		w.respond(errHandoffRefused)
	}
	refuse(d)
	b.settleWaiting(d.uuid, refuse)
	if !d.receipts || d.answer != nil && !d.saving {
		return
	}
	s := b.attemptOf(d)
	s.refused++
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Reason: errHandoffRefused.Error(), Outcome: receiptHandoffRefused}},
		durable: func() {}, unwritable: keepTrying})
}
