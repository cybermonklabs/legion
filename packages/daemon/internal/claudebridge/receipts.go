package claudebridge

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"
)

// A receipts connection is an inbox connection whose one opening line is
// {"kind":"receipts","id":"<id>"}: a client that marks its lines take_receipts opens it while it
// holds an attempt answered undecided, take_unrecorded or frame_unrecorded, and while it watches
// a person's Send answered codeTranscriptUnread. The bridge writes on it each settled or refused
// line the journal holds durable and the client has not acknowledged (Journal.Receipts), every one
// again on each new connection, and each new one as it becomes durable; the opening line gets no
// answer of its own. The client answers each with
// {"kind":"ack","id":"<delivery id>","uuid":"<attempt uuid>","of":"settled"|"refused","count":n},
// count only for a refused line, and the bridge journals the ack, which retires that line. A
// refused line of a stop's withdrawal, the one refusal whose record carries a reason, says so
// ("withdrawn":true) and carries the stop's words as its error.
//
// A marked person's Send the bridge wrote and answered codeTranscriptUnread at its bound keeps an
// owed mark (markUnread), as one a restart whose read failed keeps (recoverAttempt). The later
// take that decides it owes its client a settled line, and a later non-take a refused line: a read
// that finds its row (decideLate), Claude Code's drop of it unrun at a stop's own cancel
// (lateDropped), a restart's read, or a replay's own evidence. While such a mark waits, the bridge
// reads the transcript again on its clock (rereadOwed), so a session that reads it for nothing
// else still decides the Send.
//
// A line marked row_seen is a marked person's Send whose client recorded Claude Code's own row of
// it while no take of its line reached the client: the bridge that took the line ended before it
// answered, say. The bridge never hands such a line to Claude Code (answerSeen). Where nothing it
// holds decides it, the line keeps an owed mark of its own (oweSeen), and only a read that finds
// its row takes it, which owes its client a settled line as above.

// receiptLine is one settled or refused line.
type receiptLine struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	UUID      string `json:"uuid"`
	Error     string `json:"error,omitempty"`
	Count     int    `json:"count,omitempty"`
	Withdrawn bool   `json:"withdrawn,omitempty"`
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
//
// A settled line goes out only once a sync of the transcript has covered its take's row
// (transcriptRows), since Claude Code never syncs it and the client's receipt is its last record
// of the take: a line whose row waits for its sync goes out once the sync counts it (counted), a
// line whose row no read has found yet has the transcript read for it (syncedTakeWaits), and a
// line whose row's sync failed is never written, so its client holds the Send.
func (b *bridge) publishReceipts() {
	if b.journal == nil || len(b.receiptConns) == 0 {
		return
	}
	unread := false
	var owed []JournalReceipt
	for _, r := range b.journal.Receipts() {
		if r.Of == JournalAckSettled {
			if synced, found, _ := b.rows.rowSync(r.Attempt.UUID); !synced {
				unread = unread || !found
				continue
			}
		}
		owed = append(owed, r)
	}
	if unread {
		b.readFromNow()
		b.rereadOwed()
	}
	for w := range b.receiptConns {
		for _, r := range owed {
			if w.sent[r] {
				continue
			}
			line := receiptLine{Kind: r.Of, ID: r.Attempt.ID, UUID: r.Attempt.UUID}
			if r.Of == JournalAckRefused {
				line.Error, line.Count, line.Withdrawn = cmp.Or(r.Reason, refusedReason), r.Count, r.Reason != ""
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

// syncedTakeWaits is whether a person's Send taken waits for a read to find its row, or for a sync
// that a file that could not be opened stopped (answerSynced), or a settled line the journal owes
// does (publishReceipts).
func (b *bridge) syncedTakeWaits() bool {
	return slices.ContainsFunc(b.syncWaits, func(w syncWait) bool {
		synced, _, lost := b.rows.rowSync(w.d.uuid)
		return !synced && !lost
	}) || b.journal != nil && slices.ContainsFunc(b.journal.Receipts(), func(r JournalReceipt) bool {
		synced, _, lost := b.rows.rowSync(r.Attempt.UUID)
		return r.Of == JournalAckSettled && !synced && !lost
	})
}

// syncWait is a person's Send whose take is durable and whose answer waits for a sync of the
// transcript to cover its row (answerSynced), within bound while no read has found that row.
type syncWait struct {
	d     delivery
	bound <-chan time.Time
}

// answerSynced answers d, whose take is durable, taken. A person's Send whose client takes
// receipts is answered so only once a sync covers its row (transcriptRows): Claude Code never
// syncs its transcript, and that client keeps the take as its final record, so a take answered
// before the sync could outlive the row a machine crash drops. Until then its answer waits
// (syncWaits), and no other line's answer, read, stop or append waits on it. It is answered
// transcript_unread where no sync can cover its row, or where no read has found the row within
// unreadBound of the take (refuseUnsynced); a row a read has found waits for its sync. An attempt
// an earlier bridge handed over whose row the restart's read did not find is answered so at once:
// the Claude Code that took it is gone, so no later row of it comes. Every other delivery is
// answered taken at once.
func (b *bridge) answerSynced(d delivery) {
	if true || !d.receipts || d.message == "" || d.answer == nil {
		d.respond(nil)
		return
	}
	s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]
	switch synced, found, lost := b.rows.rowSync(d.uuid); {
	case synced:
		d.respond(nil)
	case lost:
		b.refuseUnsynced(d, "no sync of the transcript can cover its row", false)
	case !found && s != nil && s.earlier && s.outcome == recoveredTaken:
		b.refuseUnsynced(d, "the restart's read of the transcript found no row of it", false)
	default:
		b.log.Printf("Envoy delivery %s is taken, and is answered once a sync of the transcript covers its row", d.id)
		b.syncWaits = append(b.syncWaits, syncWait{d: d, bound: b.cfg.clock().After(unreadBound)})
		if !found {
			b.readFromNow()
		}
		b.rereadOwed()
	}
}

// answerSyncWaits answers each Send of syncWaits whose row a sync has covered taken, and each
// whose row no sync can cover transcript_unread.
func (b *bridge) answerSyncWaits() {
	b.syncWaits = slices.DeleteFunc(b.syncWaits, func(w syncWait) bool {
		switch synced, _, lost := b.rows.rowSync(w.d.uuid); {
		case synced:
			b.log.Printf("Envoy delivery %s is answered taken: a sync of the transcript covers its row", w.d.id)
			w.d.respond(nil)
		case lost:
			b.refuseUnsynced(w.d, "no sync of the transcript can cover its row", false)
		default:
			return false
		}
		return true
	})
}

// syncBound is the bound of the oldest Send of syncWaits that has one, nil where none does.
func (b *bridge) syncBound() <-chan time.Time {
	for _, w := range b.syncWaits {
		if w.bound != nil {
			return w.bound
		}
	}
	return nil
}

// expireSyncWait ends the bound of the oldest Send of syncWaits that has one: answered
// transcript_unread where no read has found its row, or waiting on for its sync where one has.
func (b *bridge) expireSyncWait() {
	i := slices.IndexFunc(b.syncWaits, func(w syncWait) bool { return w.bound != nil })
	if _, found, _ := b.rows.rowSync(b.syncWaits[i].d.uuid); found {
		b.syncWaits[i].bound = nil
		return
	}
	d := b.syncWaits[i].d
	b.syncWaits = slices.Delete(b.syncWaits, i, i+1)
	b.refuseUnsynced(d, fmt.Sprintf("no read found its row within %v of its take", unreadBound), true)
}

// refuseUnsynced answers d, a person's Send whose take is durable and whose row no sync covers
// (why), codeTranscriptUnread: whether Claude Code's record of it survives a crash is unknown.
// Where that row may still be written and synced (owe), its owed mark (markUnread) has its take
// owe its client a settled line, which goes out once a sync covers the row (publishReceipts);
// where no sync can cover it, or the Claude Code that took it is gone without one, none follows.
func (b *bridge) refuseUnsynced(d delivery, why string, owe bool) {
	b.log.Printf("Envoy delivery %s is taken, but %s: it is answered %s", d.id, why, codeTranscriptUnread)
	if !owe {
		d.refuse(codeTranscriptUnread, "Claude Code took this Send, but whether its record survives a machine crash is unknown: "+why+"; it is not written again")
		return
	}
	d.refuse(codeTranscriptUnread, "Claude Code took this Send, but whether its record survives a machine crash is unknown: "+why+"; it is not written again, and a settled line follows once the bridge has synced its row")
	b.markUnread(d)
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
// its attempt owe a settled or refused line (Journal.Receipts), and once durable has the transcript
// read again until one does (rereadOwed). Only an attempt whose handover the journal holds gets
// one, since only such an attempt owes a line.
func (b *bridge) markUnread(d delivery) {
	if !d.receipts || d.message == "" {
		return
	}
	if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; s == nil || s.handover == nil {
		return
	}
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: b.rereadOwed, unwritable: keepTrying})
}

// errSeenRefused answers a line marked row_seen whose attempt the journal holds refused: evidence
// decided that Claude Code did not take the attempt's line, which a row its client recorded does
// not overturn here.
var errSeenRefused = errors.New("the bridge refused this attempt on evidence that Claude Code did not take its line")

// answerSeen answers d, a line marked row_seen, and never hands it to Claude Code: its client
// recorded Claude Code's row of it, and a second hand-over would be a second user row. Only the
// row, or what the bridge decides of the attempt by it, answers the line; a handover record alone
// proves no take. A take the journal holds answers it taken, and a refusal there answers it
// refused (errSeenRefused). An attempt an earlier bridge handed over is answered as the restart
// decides it (answeredFromJournal): taken on its row, or as the frame the restart replays once,
// where a read that succeeded finds no row, is decided (C1); until the restart has decided it, and
// while its read fails, the line is owed (oweSeen), and that decision answers it. A frame of its
// UUID this bridge holds answers it as that frame is decided, as it answers a client's
// resubmission of a frame it holds (answeredNatively, joinHeld), and a row of its UUID in the
// loaded snapshot of the transcript answers it taken once that take is durable (answerTaken).
// With none of these, it is owed until a read finds its row (oweSeen). A take is answered at once
// only where a sync has covered its row; otherwise the line is owed, and its settled line follows
// once one has (publishReceipts).
func (b *bridge) answerSeen(d delivery) {
	s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]
	earlier := s != nil && s.handover != nil && s.earlier
	_, written := b.native[d.uuid]
	synced, _, _ := b.rows.rowSync(d.uuid)
	switch {
	case s != nil && s.taken && synced:
		b.log.Printf("Envoy delivery %s, whose client saw its row, is taken: the journal holds its take", d.id)
		d.respond(nil)
	case s != nil && s.refused > 0:
		b.log.Printf("Envoy delivery %s, whose client saw its row, is refused: the journal holds a refusal of its attempt", d.id)
		d.respond(errSeenRefused)
	case s != nil && s.taken:
		b.oweSeen(d)
	case earlier && (!b.recovered || s.outcome == recoveredOwed || s.outcome == recoveredTaken && !synced):
		b.oweSeen(d)
	case earlier && b.answeredFromJournal(&d):
		b.log.Printf("Envoy delivery %s, whose client saw its row, is answered as the restart decided its attempt (%s)", d.id, s.outcome)
	case b.holdsDelivery(d.uuid):
		b.log.Printf("Envoy delivery %s, whose client saw its row, is answered as the frame of its UUID the bridge holds", d.id)
		if b.native == nil || !b.answeredNatively(d, b.queue, false) {
			b.joinHeld(d, b.queue)
		}
	case written && synced:
		b.log.Printf("Envoy delivery %s, whose client saw its row, is in the native transcript, so Claude Code took it", d.id)
		b.answerTaken(d, JournalEvidenceRow)
	default:
		b.oweSeen(d)
	}
}

// oweSeen keeps d, a line marked row_seen that nothing the bridge holds decides yet, owed and
// unwritten. Its owed mark carries its message and receipts mark (markRecord), which no handover
// record of this bridge's may hold, so the take or refusal that later decides its attempt owes its
// client a settled or refused line (Journal.Receipts): a read of the native transcript that finds
// its row (decideLate), or, for an attempt an earlier bridge handed over, the restart's decision
// of it once a read of the restored transcript succeeds (recoverAttempt). Once the mark is durable
// the transcript is read from now, and again on the clock while it waits (rereadOwed). Its line is
// answered undecided once the mark is durable, or once the journal fails to record it: neither a
// take nor a refusal, so its client holds the Send until that line. A read that fails leaves it
// owed, and so does a native read that finds no row.
func (b *bridge) oweSeen(d delivery) {
	b.log.Printf("Envoy delivery %s, whose client saw its row, is not handed to Claude Code: it is owed until its row, or the restart's decision of its attempt, decides it", d.id)
	answered := false
	undecided := func() {
		if answered {
			return
		}
		answered = true
		d.refuse(codeUndecided, "no record or read of this bridge decides this Send yet; it is never written, and a settled or refused line follows once its row, or the restart's decision of its attempt, decides it")
	}
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)},
		durable: func() {
			undecided()
			b.readFromNow()
			b.rereadOwed()
		},
		unwritable: func(err error) bool {
			b.log.Printf("the owed mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			undecided()
			return true
		}})
}

// decideLate takes each person's Send an owed mark keeps that no take or refused record answers
// (Journal.owedSends) and nothing else of the bridge holds (holdsDelivery, decisionQueued), at the
// end of a read that succeeded, where the loaded snapshot records its row: its take, once durable,
// ends its hold and sends its settled line (answerTaken). Nothing here refuses one. The absence of
// its row proves no non-take: the row can come later, and a fold carries a Send with no row of its
// own. Nor does a final state of its own alone, started or not. The capture's witness that no
// model answered after its hand-over would prove one only once the Claude Code it went to is gone,
// since a live Claude Code may still hold the frame queued, and it needs the sidechain files no
// read here reads (absenceUnproved). So the bridge, which may refuse by the witness but need not,
// never does: such a Send stays owed until its row, a stop's cancel drop (lateDropped) or the next
// restart decides it (recoverAttempt), however many reads find no row (rereadOwed).
func (b *bridge) decideLate() {
	if b.journal == nil {
		return
	}
	for _, late := range b.journal.owedSends() {
		a := late.attempt
		if _, written := b.native[a.UUID]; !written || b.holdsDelivery(a.UUID) || b.decisionQueued(a) {
			continue
		}
		b.log.Printf("Envoy delivery %s, which an owed mark keeps, is in the native transcript, so Claude Code took it: a settled line follows once its take is durable", a.ID)
		delete(b.handed, a.UUID)
		b.answerTaken(delivery{id: a.ID, uuid: a.UUID, message: late.message, receipts: true}, JournalEvidenceRow)
	}
}

// lateDropped withdraws the owed Send of the frame uuid, one an owed mark keeps that no take or
// refused record answers and nothing else of the bridge holds, which Claude Code dropped unrun at a
// stop's own cancel (withdrawCancelled): its word that the frame never ran, the one positive
// evidence of a non-take this bridge reads. It records what a restart's withdrawal of a Send a stop
// targeted records (withdrawStopped): the withdrawal of its message, so no later restart hands it
// over again after its client was told to send it again, and its refusal with the stop's words,
// whose refused line says the stop withdrew it (recordWithdrawal).
func (b *bridge) lateDropped(uuid string) {
	h := b.handed[uuid]
	if b.journal == nil || h == nil || h.stop == nil {
		return
	}
	for _, late := range b.journal.owedSends() {
		a := late.attempt
		if a.UUID != uuid || b.holdsDelivery(uuid) || b.decisionQueued(a) {
			continue
		}
		b.log.Printf("Envoy delivery %s, answered %s, was dropped unrun at a stop's cancel, so Claude Code did not take it: it is withdrawn, and a refused line follows", a.ID, codeTranscriptUnread)
		d := delivery{id: a.ID, uuid: a.UUID, message: late.message, receipts: true, owned: true}
		b.retireHeld(d)
		b.notTaken(d)
		b.recordWithdrawal(d, stopReason(h.stop))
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
// receipt_required or marked row_seen (oweSeen), that a durable owed mark keeps and that no durable
// take or refused record answers, in the order of their marks.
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
		case JournalHandover, JournalHeld, JournalOwed:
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
