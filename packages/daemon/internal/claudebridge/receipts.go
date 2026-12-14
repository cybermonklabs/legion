package claudebridge

import (
	"cmp"
	"encoding/json"
	"net"
	"slices"
)

// A receipts connection is an inbox connection whose one opening line is
// {"kind":"receipts","id":"<id>"}: a client that marks its lines take_receipts opens it while it
// holds an attempt answered undecided, take_unrecorded or frame_unrecorded, and while it watches
// a person's Send answered codeTranscriptUnread. The bridge writes on it each settled or refused
// line the journal holds durable and the client has not acknowledged (Journal.Receipts), every one
// again on each new connection, and each new one as it becomes durable; the opening line gets no
// answer of its own. The client answers each with
// {"kind":"ack","id":"<delivery id>","uuid":"<attempt uuid>","of":"settled"|"refused","count":n},
// count only for a refused line, and the bridge journals the ack, which retires that line.
//
// A marked person's Send the bridge wrote and answered codeTranscriptUnread at its bound keeps an
// owed mark (markUnread), as one a restart whose read failed keeps (recoverAttempt). The later
// take that decides it owes its client a settled line, and a later non-take a refused line: a read
// that finds its row, or that started after its step's end and finds none (decideLate), a
// restart's read, or a replay's own evidence.

// receiptLine is one settled or refused line.
type receiptLine struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	UUID  string `json:"uuid"`
	Error string `json:"error,omitempty"`
	Count int    `json:"count,omitempty"`
}

// receiptAck is a client's acknowledgement of one receipt line.
type receiptAck struct {
	ID    string `json:"id"`
	UUID  string `json:"uuid"`
	Of    string `json:"of"`
	Count int    `json:"count"`
}

// receiptsWatch is one receipts connection: lines holds what the loop has for its writer, sent
// each receipt the loop has handed it, and dropped is closed where its writer fell behind.
type receiptsWatch struct {
	id       string
	lines    chan receiptLine
	sent     map[JournalReceipt]bool
	dropped  chan struct{}
	peerGone chan struct{}
}

func newReceiptsWatch(id string) *receiptsWatch {
	return &receiptsWatch{id: id, lines: make(chan receiptLine, inboxPending), sent: make(map[JournalReceipt]bool),
		dropped: make(chan struct{}), peerGone: make(chan struct{})}
}

// refusedReason is the error a refused line carries: Claude Code ended the frame's turn before it
// checked its prompt (A2), a positive non-take.
const refusedReason = "Claude Code refused this delivery before it checked its prompt"

// readAcks reads a receipts connection's acknowledgements and hands each to the loop, until the
// client closes the connection.
func readAcks(reader interface{ ReadBytes(byte) ([]byte, error) }, w *receiptsWatch, hand func(event) bool) {
	defer close(w.peerGone)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var ack struct {
			Kind string `json:"kind"`
			receiptAck
		}
		if json.Unmarshal(line, &ack) != nil || ack.Kind != "ack" || ack.ID == "" || ack.UUID == "" {
			continue
		}
		if !hand(event{ack: &ack.receiptAck}) {
			return
		}
	}
}

// serveReceipts writes the receipt lines the loop hands w, until the client goes, the loop drops
// w, or the inbox stops.
func serveReceipts(conn net.Conn, encoder *json.Encoder, w *receiptsWatch, hand func(event) bool, stop <-chan struct{}) {
	if !hand(event{receipts: w}) {
		return
	}
	defer hand(event{unreceipts: w})
	for {
		select {
		case line := <-w.lines:
			if err := encoder.Encode(line); err != nil {
				_ = conn.Close()
				return
			}
		case <-w.peerGone:
			return
		case <-w.dropped:
			_ = conn.Close()
			return
		case <-stop:
			return
		}
	}
}

// addReceipts takes a new receipts connection and writes it every receipt the journal owes.
func (b *bridge) addReceipts(w *receiptsWatch) {
	if b.receiptConns == nil {
		b.receiptConns = make(map[*receiptsWatch]struct{})
	}
	b.receiptConns[w] = struct{}{}
	b.log.Printf("receipts connection %s opened", w.id)
	b.publishReceipts()
}

func (b *bridge) removeReceipts(w *receiptsWatch) {
	delete(b.receiptConns, w)
}

// publishReceipts writes on each receipts connection each receipt the journal owes that it has
// not written there yet. A connection whose writer has fallen inboxPending lines behind is closed;
// its client reconnects and is written every one again.
func (b *bridge) publishReceipts() {
	if b.journal == nil || len(b.receiptConns) == 0 {
		return
	}
	owed := b.journal.Receipts()
	for w := range b.receiptConns {
		for _, r := range owed {
			if w.sent[r] {
				continue
			}
			line := receiptLine{Kind: r.Of, ID: r.Attempt.ID, UUID: r.Attempt.UUID}
			if r.Of == JournalAckRefused {
				line.Error, line.Count = cmp.Or(r.Reason, refusedReason), r.Count
			}
			select {
			case w.lines <- line:
				w.sent[r] = true
			default:
				b.log.Printf("closing receipts connection %s, which stopped reading", w.id)
				delete(b.receiptConns, w)
				close(w.dropped)
			}
			if _, open := b.receiptConns[w]; !open {
				break
			}
		}
	}
}

// acknowledged journals a client's ack of a receipt line, which retires it once durable.
func (b *bridge) acknowledged(a receiptAck) {
	record := JournalRecord{Kind: JournalAck, ID: a.ID, UUID: a.UUID, Of: a.Of}
	if a.Of == JournalAckRefused {
		record.Count = a.Count
	}
	if err := checkJournalRecord(record); err != nil {
		b.log.Printf("ignoring an ack of %s: %v", a.ID, err)
		return
	}
	b.record(&journalOp{records: []JournalRecord{record},
		durable: func() { b.log.Printf("the %s line of Envoy delivery %s is acknowledged", a.Of, a.ID) },
		unwritable: func(err error) bool {
			b.log.Printf("the ack of %s's %s line waits for the journal: %v", a.ID, a.Of, err)
			return true
		}})
}

// markUnread keeps d, a person's Send marked take_receipts that the bridge wrote and has just
// answered codeTranscriptUnread, owed: its owed mark makes the take or refusal that later decides
// its attempt owe a settled or refused line (Journal.Receipts). Only an attempt whose handover the
// journal holds gets one, since only such an attempt owes a line.
func (b *bridge) markUnread(d delivery) {
	if !d.receipts || d.message == "" {
		return
	}
	if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; s == nil || s.handover == nil {
		return
	}
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: func() {}, unwritable: keepTrying})
}

// decideLate decides each person's Send an owed mark keeps that no take or refused record answers
// (Journal.owedSends) and nothing else of the bridge holds (holdsDelivery, decisionQueued), at the
// end of read, a read that succeeded: taken where the loaded snapshot records its row, and not
// taken where it does not and read is the first read that started after its step's end (unread)
// under the reads' rule, before Claude Code has reported a lifecycle state. A restart's owed Send
// is in no such read, so a read decides it only where its row is there. Each is answered as
// evidence answers a marked line already answered: its take, once durable, ends its hold and
// sends its settled line, and its non-take sends a refused line (answerTaken, answerNotTaken).
func (b *bridge) decideLate(read uint64) {
	if b.journal == nil {
		return
	}
	for _, late := range b.journal.owedSends() {
		a := late.attempt
		if b.holdsDelivery(a.UUID) || b.decisionQueued(a) {
			continue
		}
		d := delivery{id: a.ID, uuid: a.UUID, message: late.message, receipts: true}
		_, written := b.native[a.UUID]
		from, unread := b.unread[a.UUID]
		switch {
		case written:
			b.log.Printf("Envoy delivery %s, answered %s, is in the native transcript, so Claude Code took it: a settled line follows once its take is durable", a.ID, codeTranscriptUnread)
			delete(b.handed, a.UUID)
			b.answerTaken(d, JournalEvidenceRow)
		case unread && from <= read && !b.lifecycleSeen:
			b.log.Printf("Envoy delivery %s, answered %s, is not in the native transcript, which a read that started after its step's end read, so Claude Code did not take it: a refused line follows", a.ID, codeTranscriptUnread)
			delete(b.handed, a.UUID)
			b.answerNotTaken(d)
		}
	}
}

// holdsDelivery is whether a delivery of uuid waits in the bridge for evidence, a record or the
// queue, whose own route decides its attempt.
func (b *bridge) holdsDelivery(uuid string) bool {
	same := func(d delivery) bool { return d.uuid == uuid }
	return b.recordingUUID == uuid || slices.ContainsFunc(b.queue, same) || slices.ContainsFunc(b.taking, same) ||
		slices.ContainsFunc(b.unechoed, same) || slices.ContainsFunc(b.pending, same) || slices.ContainsFunc(b.undecided, same) ||
		slices.ContainsFunc(b.settling, func(p *turnStop) bool { return slices.ContainsFunc(p.taking, same) }) || b.withholds(uuid)
}

// decisionQueued is whether a take or refused record of a waits for the journal: the records of
// an op queued, in flight or unconfirmed, which Journal.owedSends does not read yet.
func (b *bridge) decisionQueued(a JournalAttempt) bool {
	for _, ops := range [][]*journalOp{b.journalOps, b.journalFlight, b.unconfirmed} {
		for _, op := range ops {
			if slices.ContainsFunc(op.records, func(r JournalRecord) bool {
				return (r.Kind == JournalTake || r.Kind == JournalRefused) && r.ID == a.ID && r.UUID == a.UUID
			}) {
				return true
			}
		}
	}
	return false
}

// owedSend is an attempt of a person's Send that an owed mark keeps, and its Dispatch message.
type owedSend struct {
	attempt JournalAttempt
	message string
}

// owedSends is each attempt of a person's Send, handed over or saved behind undecided input with
// receipt_required, that a durable owed mark keeps and that no durable take or refused record
// answers, in the order of their marks.
func (j *Journal) owedSends() []owedSend {
	j.mu.Lock()
	defer j.mu.Unlock()
	durable := j.entries[:j.durable]
	var order []JournalAttempt
	type state struct {
		message  string
		answered bool
	}
	var owed map[JournalAttempt]state
	for _, entry := range durable {
		if r := entry.record; r.Kind == JournalOwed {
			a := JournalAttempt{ID: r.ID, UUID: r.UUID}
			if _, ok := owed[a]; !ok {
				if owed == nil {
					owed = make(map[JournalAttempt]state)
				}
				owed[a] = state{}
				order = append(order, a)
			}
		}
	}
	if owed == nil {
		return nil
	}
	for _, entry := range durable {
		r := entry.record
		a := JournalAttempt{ID: r.ID, UUID: r.UUID}
		s, ok := owed[a]
		if !ok {
			continue
		}
		switch r.Kind {
		case JournalHandover, JournalHeld:
			if r.ReceiptRequired && r.Message != "" {
				s.message = r.Message
			}
		case JournalTake, JournalRefused:
			s.answered = true
		}
		owed[a] = s
	}
	sends := make([]owedSend, 0, len(order))
	for _, a := range order {
		if s := owed[a]; s.message != "" && !s.answered {
			sends = append(sends, owedSend{attempt: a, message: s.message})
		}
	}
	return sends
}
