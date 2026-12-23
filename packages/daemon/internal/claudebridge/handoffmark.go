package claudebridge

import (
	"errors"
	"time"
)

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
// Stop withdraws a line that waits as it withdraws any queued line. Where Dispatch refuses the
// record for good, the client sends the ack of handoff_refused in place of this one, and the line
// never goes to Claude Code (handoffRefused). The ack is not journaled, and is forgotten once the
// line goes: Dispatch keeps the first record, so a later bridge, or a frame given back and handed
// over again, asks again at no cost but the round trip.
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

// errHandoffRefused answers a line whose client reported that Dispatch refused its Send's handoff
// record for good (handoffRefused).
var errHandoffRefused = errors.New("Dispatch refused this Send's handoff record for good, as its client reported; the Legion bridge never hands this line to Claude Code, and this refusal claims no take and no write")

// handoffRefused takes a client's ack of handoff_refused (receiptHandoffRefused): Dispatch will
// never hold the handoff record of the Send at the queue's head, so its client gives that Send up,
// and the line never goes to Claude Code. Only the exact form counts, of the attempt whose handoff
// record the bridge asked for and still waits for there: any other ack of handoff_refused retires
// nothing, and the line waits for its record. The line leaves the queue refused (refuseHandoff),
// and the queue behind it goes on.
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
	// untakenAhead reads a row announcement that outlives its line as a frame the queue still
	// waits on, which would hold each later Send behind_undecided.
	if w := b.rehanding; w != nil && w.attempt == attempt {
		b.rehanding = nil
	}
	b.log.Printf("Envoy delivery %s is refused: its client reports that Dispatch refused its handoff record for good, so it never goes to Claude Code, and the lines behind it go on", d.id)
	b.refuseHandoff(d)
	b.startQueued()
}

// refuseHandoff answers d, a line whose client reported that Dispatch refused its Send's handoff
// record for good, refused, and so each line that waits on it (settleWaiting); the session holds it
// no more (retireHeld). A line whose answer is owed gets the plain refusal errHandoffRefused at once.
// A marked line answered undecided already, or as its saved frame is made durable (saveBehind,
// restoreHeld), gets its attempt's next refusal recorded, with errHandoffRefused's words as Reason
// and handoff_refused as Outcome: once durable, it sends the refused line its client holds the Send
// until (Journal.Receipts), and no later bridge hands that saved frame over (restoreHeld).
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
