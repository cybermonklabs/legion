package claudebridge

import "time"

// receiptHandoff is the kind of the receipts line that asks a client to record a Send's handoff
// in Dispatch, the word a receipts opening line lists to read it, and the line an ack of it names.
// A line marked handoff_record (InboxDelivery.HandoffRecord) is a person's Send its client
// accepted as its user's turn. Before the bridge hands such a line to Claude Code the first time
// in this process, it writes {"kind":"handoff","id":"<delivery id>","uuid":"<attempt uuid>"} on
// each receipts connection that reads handoff and waits for
// {"kind":"ack","id":...,"uuid":...,"of":"handoff"}, which the client sends only once Dispatch
// holds the record. Dispatch's gone deadline and the live view read that record: a gone session's
// Send whose handoff is recorded may already have arrived, and one whose handoff is not never
// left its client. So the bridge asks only at the moment it would write the line, never while the
// line waits behind a running turn or a read, and the line, with the queue behind it, waits for
// the ack with no bound: no Send goes to Claude Code while Dispatch cannot take the record, and a
// Stop withdraws a line that waits as it withdraws any queued line. The ack is not journaled, and
// is forgotten once the line goes: Dispatch keeps the first record, so a later bridge, or a frame
// given back and handed over again, asks again at no cost but the round trip.
const receiptHandoff = "handoff"

// receiptHandoffRefused is the word of the ack a client sends in place of a handoff line's ack
// where Dispatch refused that Send's handoff record for good, as only Dispatch's own 404
// MESSAGE_NOT_FOUND or 403 ACCEPT_FORBIDDEN does:
// {"kind":"ack","id":"<delivery id>","uuid":"<attempt uuid>","of":"handoff_refused"}, with no count.
const receiptHandoffRefused = "handoff_refused"

// handoffWait is the request for the handoff record of the line at the queue's head: the attempt
// it names, each receipts connection it went out on, and when the bridge asked.
type handoffWait struct {
	attempt JournalAttempt
	sent    map[*receiptsWatch]bool
	asked   time.Time
}

// awaitsHandoff is whether the line at the queue's head is marked handoff_record and no client has
// recorded its attempt's handoff in this process yet (handoffAcked).
func (b *bridge) awaitsHandoff() bool {
	if len(b.queue) == 0 || !b.queue[0].handoffRecord {
		return false
	}
	_, recorded := b.recordedHandoffs[JournalAttempt{ID: b.queue[0].id, UUID: b.queue[0].uuid}]
	return !recorded
}

// askHandoff asks for the handoff record of the line at the queue's head where nothing but that
// record holds it back (sendableBeforeHandoff), and writes the request on each receipts connection
// that reads handoff and has not had it (announceHandoff).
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

// announceHandoff writes the request for the handoff record the bridge waits for on each receipts
// connection that reads handoff and has not had it, a connection opened after the request among
// them (addReceipts). A request whose line left the queue's head, as a Stop withdraws it, ends.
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

// handoffAcked takes a client's ack of a handoff line: Dispatch holds the record, so the line goes
// to Claude Code in its order. The time from the request to the ack is the time the record adds
// to the handoff.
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
