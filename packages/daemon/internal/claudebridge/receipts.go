package claudebridge

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/google/uuid"
)

type receiptLine struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	UUID      string `json:"uuid"`
	Error     string `json:"error,omitempty"`
	Count     int    `json:"count,omitempty"`
	Withdrawn bool   `json:"withdrawn,omitempty"`
	RowUUID   string `json:"row_uuid,omitempty"`
	Drop      string `json:"drop,omitempty"`

	Taken *takenReport `json:"taken,omitempty"`
}

type receiptAck struct {
	ID    string `json:"id"`
	UUID  string `json:"uuid"`
	Of    string `json:"of"`
	Count int    `json:"count"`
}

type receiptsWatch struct {
	id                      string
	lines                   chan receiptLine
	sent                    map[JournalReceipt]bool
	unsynced, taken, rehand bool
	handoff                 bool
	dropped                 chan struct{}
	peerGone                chan struct{}
}

func newReceiptsWatch(id string) *receiptsWatch {
	return &receiptsWatch{id: id, lines: make(chan receiptLine, inboxPending), sent: make(map[JournalReceipt]bool),
		dropped: make(chan struct{}), peerGone: make(chan struct{})}
}

const refusedReason = "Claude Code refused this delivery before it checked its prompt"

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

func (b *bridge) addReceipts(w *receiptsWatch) {
	if b.receiptConns == nil {
		b.receiptConns = make(map[*receiptsWatch]struct{})
	}
	b.receiptConns[w] = struct{}{}
	b.log.Printf("receipts connection %s opened", w.id)
	b.publishReceipts()
	b.announceRehand()
	b.announceHandoff()
}

func (b *bridge) removeReceipts(w *receiptsWatch) {
	delete(b.receiptConns, w)
}

func (b *bridge) publishReceipts() {
	if b.journal == nil {
		return
	}
	unread := false
	var owed []JournalReceipt
	settling, late := make(map[JournalAttempt]bool), make(map[JournalAttempt]bool)
	for _, r := range b.journal.Receipts() {
		switch r.Of {
		case JournalAckSettled:
			if synced, found, lost := b.rows.rowSync(b.rowOf(r.Attempt)); !synced {
				if b.lostNow(r.Attempt, lost) {
					b.recordUnsynced(r.Attempt, unsyncedLost)
				} else {
					b.awaitSettled(r.Attempt)
				}
				unread = unread || !found && !lost
				continue
			}
			settling[r.Attempt] = true
		case JournalAckTaken:
			late[r.Attempt] = true
		}
		owed = append(owed, r)
	}
	for a := range settling {
		delete(late, a)
	}
	if len(b.receiptConns) == 0 {
		return
	}
	if unread {
		b.readFromNow()
		b.rereadOwed()
	}
	for w := range b.receiptConns {
		for _, r := range owed {
			if w.sent[r] || r.Of == JournalAckUnsynced && !w.unsynced || r.Of == JournalAckTaken && (!w.taken || !late[r.Attempt]) {
				continue
			}
			line := receiptLine{Kind: r.Of, ID: r.Attempt.ID, UUID: r.Attempt.UUID}
			switch r.Of {
			case JournalAckSettled:
				line.RowUUID = b.namedRow(r.Attempt)
			case JournalAckRefused:
				line.Error, line.Count, line.Withdrawn, line.Drop = cmp.Or(r.Reason, refusedReason), r.Count, r.Reason != "" && r.Outcome == "", r.Drop
			case JournalAckUnsynced:
				line.Error, line.Taken = r.Reason, b.takenOf(r.Attempt)
				if line.Taken == nil && late[r.Attempt] {
					line.Taken = &takenReport{Reason: takenRowUnsaved}
				}
			case JournalAckTaken:
				line.Taken = &takenReport{Reason: takenRowUnsaved}
			}
			if !b.sendReceipt(w, line) {
				break
			}
			w.sent[r] = true
			if r.Of != JournalAckRefused {
				b.endAwaitingTake(r.Attempt)
			}
		}
	}
}

func (b *bridge) sendReceipt(w *receiptsWatch, line receiptLine) bool {
	select {
	case w.lines <- line:
		return true
	default:
		b.log.Printf("closing receipts connection %s, which stopped reading", w.id)
		delete(b.receiptConns, w)
		close(w.dropped)
		return false
	}
}

func (b *bridge) awaitTake(d delivery) {
	if b.cfg.Held == nil {
		return
	}
	key := JournalAttempt{ID: d.id, UUID: d.uuid}
	if held, ok := b.heldSends[key]; ok && held.reason == HeldAwaitingTake {
		return
	}
	s, ok := heldTarget(d)
	if !ok {
		return
	}
	s.reason = HeldAwaitingTake
	if b.heldSends == nil {
		b.heldSends = make(map[JournalAttempt]heldLine)
	}
	b.heldSends[key] = s
	b.reportHeld(s, HeldAwaitingTake)
}

func (b *bridge) awaitSettled(a JournalAttempt) {
	if b.cfg.Held == nil || !b.holdsForSettled(a) {
		return
	}
	if _, held := b.heldSends[a]; !held {
		b.awaitTake(b.heldDelivery(a))
	}
}

func (b *bridge) holdsForSettled(a JournalAttempt) bool {
	s := b.attempts[a]
	return b.recovered && (s == nil || !s.unsynced)
}

func (b *bridge) heldDelivery(a JournalAttempt) delivery {
	d := delivery{id: a.ID, uuid: a.UUID}
	if s := b.attempts[a]; s != nil {
		if r := cmp.Or(s.handover, s.held); r != nil {
			d.legacy, d.message = r.LegacyUUID, r.DispatchMessageID
			return d
		}
	}
	for _, r := range b.journal.Records() {
		if (r.Kind == JournalOwed || r.Kind == JournalUndecided) && r.ID == a.ID && r.UUID == a.UUID && r.DispatchMessageID != "" {
			d.message = r.DispatchMessageID
			break
		}
	}
	return d
}

func (b *bridge) endAwaitingTake(a JournalAttempt) {
	if s, ok := b.heldSends[a]; ok && s.reason == HeldAwaitingTake {
		b.reportHeld(s, HeldNone)
		delete(b.heldSends, a)
	}
}

const unsyncedLost = "no sync of the transcript can cover its row"

const unsyncedRestored = "the restored transcript holds no row of it, and no sync before the next start can cover one"

func (b *bridge) lostNow(a JournalAttempt, lost bool) bool {
	return lost && !b.awaitsEcho(a)
}

func (b *bridge) recordUnsynced(a JournalAttempt, why string) {
	s := b.stateOf(a)
	if s.unsynced {
		return
	}
	s.unsynced = true
	b.log.Printf("Envoy delivery %s is taken, but %s: a receipts connection that reads it is sent a %s line", a.ID, why, JournalAckUnsynced)
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalUnsynced, ID: a.ID, UUID: a.UUID, Reason: why}}, durable: func() {}, unwritable: keepTrying})
}

func (b *bridge) recordUntold(d delivery) {
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	s := b.stateOf(a)
	if s.unsynced || s.handover == nil {
		return
	}
	s.unsynced = true
	b.log.Printf("Envoy delivery %s stays undecided past %v: a receipts connection that reads it is sent a %s line", d.id, unreadBound, JournalAckUnsynced)
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d), {Kind: JournalUnsynced, ID: a.ID, UUID: a.UUID, Reason: untoldReason}},
		durable: b.rereadOwed, unwritable: keepTrying})
}

func (b *bridge) syncedTakeWaits() bool {
	waits := func(a JournalAttempt) bool {
		synced, _, lost := b.rows.rowSync(b.rowOf(a))
		return !synced && !lost
	}
	return slices.ContainsFunc(b.syncWaits, func(w *syncWait) bool { return waits(w.attempt()) }) ||
		slices.ContainsFunc(b.rowWaits, func(w rowWait) bool { return waits(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}) }) ||
		b.journal != nil && slices.ContainsFunc(b.journal.Receipts(), func(r JournalReceipt) bool {
			return r.Of == JournalAckSettled && waits(r.Attempt)
		})
}

type syncWait struct {
	d     delivery
	held  bool
	bound <-chan time.Time
}

func (w *syncWait) attempt() JournalAttempt { return JournalAttempt{ID: w.d.id, UUID: w.d.uuid} }

func (b *bridge) answerSynced(d delivery) {
	d = b.underRow(d)
	if !syncAnswered(d) {
		d.respond(nil)
		return
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	switch synced, found, lost := b.rows.rowSync(b.rowOf(a)); {
	case b.journal.settledAcked(a):
		b.log.Printf("Envoy delivery %s is taken: the journal holds its client's durable ack of its settled line, so it is answered taken from that record and owes no second one", d.id)
		d.respond(nil)
	case synced:
		b.settleSynced(d)
	case b.lostNow(a, lost):
		b.refuseUnsynced(d, unsyncedLost, false)
	case b.restartFoundNoRow(a, found):
		b.refuseUnsynced(d, "the restart's read of the transcript found no row of it", false)
	default:
		b.holdUnsynced(d, found)
	}
}

func (b *bridge) settledAwaitsSync(d delivery, owed, answering bool) bool {
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	synced, found, lost := b.rows.rowSync(b.rowOf(a))
	if synced || b.lostNow(a, lost) {
		return false
	}
	answered := syncAnswered(d) || answering || slices.ContainsFunc(b.syncWaits, func(w *syncWait) bool { return w.attempt() == a })
	if answered && !b.journal.settledAcked(a) && !b.restartFoundNoRow(a, found) {
		return true
	}
	return b.holdsForSettled(a) && (owed || slices.ContainsFunc(b.journal.Receipts(), func(r JournalReceipt) bool {
		return r.Of == JournalAckSettled && r.Attempt == a
	}))
}

func (b *bridge) restartFoundNoRow(a JournalAttempt, found bool) bool {
	s := b.attempts[a]
	return !found && s != nil && s.earlier && s.outcome == recoveredTaken
}

func (j *Journal) settledAcked(a JournalAttempt) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := len(j.entries) - 1; i >= 0; i-- {
		r := &j.entries[i].record
		switch {
		case r.Kind == JournalTranscriptRead:
			if i < j.durable && slices.ContainsFunc(r.Acked, func(e JournalAcked) bool { return e.ID == a.ID && e.UUID == a.UUID }) {
				return true
			}
		case r.ID != a.ID || r.UUID != a.UUID:
		case r.Kind == JournalHandover:
			return false
		case r.Kind == JournalAck && r.Of == JournalAckSettled && i < j.durable:
			return true
		}
	}
	return false
}

func owedSettled(d delivery) JournalRecord {
	mark := markRecord(JournalOwed, d)
	mark.DispatchMessageID, mark.ReceiptRequired = d.message, true
	return mark
}

func (b *bridge) settleSynced(d delivery) {
	b.log.Printf("Envoy delivery %s is taken, and is answered taken once its owed mark is durable: a sync of the transcript covers its row, so its settled line follows at once", d.id)
	answered := false
	answer := func() {
		if !answered {
			answered = true
			d.respond(nil)
		}
	}
	b.rows.pin(d.uuid)
	b.record(&journalOp{records: []JournalRecord{owedSettled(d)},
		durable: func() {
			b.rows.unpin(d.uuid)
			answer()
		},
		unwritable: func(err error) bool {
			b.log.Printf("the owed mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			answer()
			return true
		}})
}

func syncAnswered(d delivery) bool {
	return d.receipts && d.message != "" && d.answer != nil
}

func (b *bridge) holdUnsynced(d delivery, found bool) {
	b.log.Printf("Envoy delivery %s is taken, and is answered %s: its settled line follows once a sync of the transcript covers its row, or its %s line once none can", d.id, codeTakeUnrecorded, codeTranscriptUnread)
	b.awaitTake(d)
	w := &syncWait{d: d, bound: b.cfg.clock().After(unreadBound)}
	b.syncWaits = append(b.syncWaits, w)
	b.rows.pin(d.uuid)
	b.record(&journalOp{records: []JournalRecord{owedSettled(d)},
		durable: func() {
			b.rows.unpin(d.uuid)
			b.heldUnsynced(w)
		},
		unwritable: func(err error) bool {
			b.log.Printf("the owed mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			b.heldUnsynced(w)
			return true
		}})
	if !found {
		b.readFromNow()
	}
	b.rereadOwed()
}

func (b *bridge) heldUnsynced(w *syncWait) {
	if w.held {
		return
	}
	w.held = true
	w.d.refuse(codeTakeUnrecorded, "Claude Code took this Send and the bridge recorded its take, but no sync of the transcript covers its row yet; it is not written again, and a settled line follows once one does, or a transcript_unread line once none can")
	b.endSyncWaits()
}

func (b *bridge) endSyncWaits() {
	b.syncWaits = slices.DeleteFunc(b.syncWaits, func(w *syncWait) bool {
		synced, _, lost := b.rows.rowSync(b.rowOf(w.attempt()))
		return w.held && (synced || lost || w.bound == nil)
	})
}

func (b *bridge) syncBound() <-chan time.Time {
	for _, w := range b.syncWaits {
		if w.bound != nil {
			return w.bound
		}
	}
	return nil
}

func (b *bridge) expireSyncWait() {
	w := b.syncWaits[slices.IndexFunc(b.syncWaits, func(w *syncWait) bool { return w.bound != nil })]
	w.bound = nil
	if synced, _, lost := b.rows.rowSync(b.rowOf(w.attempt())); !synced && !lost {
		b.recordUnsynced(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}, fmt.Sprintf("no sync of the transcript covered its row within %v of its take", unreadBound))
	}
	b.endSyncWaits()
}

func (b *bridge) refuseUnsynced(d delivery, why string, owe bool) {
	b.log.Printf("Envoy delivery %s is taken, but %s: it is answered %s", d.id, why, codeTranscriptUnread)
	reason := "Claude Code took this Send, but whether its record survives a machine crash is unknown: " + why + "; it is not written again"
	if owe {
		reason += ", and a settled line follows once the bridge has synced its row"
	}
	if d.answer != nil {
		d.answer <- InboxAnswer{ID: d.id, Error: reason, Code: codeTranscriptUnread, Taken: b.takenOf(JournalAttempt{ID: d.id, UUID: d.uuid})}
	}
}

func (b *bridge) acknowledged(a receiptAck) {
	if a.Of == receiptRehand {
		b.rehandAcked(a)
		return
	}
	if a.Of == receiptHandoffRefused {
		b.handoffRefused(a)
		return
	}
	if a.Of == receiptHandoff {
		b.handoffAcked(a)
		return
	}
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

func (b *bridge) markUnread(d delivery) {
	if !d.receipts || d.message == "" {
		return
	}
	if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; s == nil || s.handover == nil {
		return
	}
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalOwed, d)}, durable: b.rereadOwed, unwritable: keepTrying})
}

var errSeenRefused = errors.New("the bridge refused this attempt on evidence that Claude Code did not take its line")

func (b *bridge) answerSeen(d delivery) {
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	s := b.attempts[a]
	earlier := s != nil && s.handover != nil && s.earlier
	_, written := b.native[d.uuid]
	synced, _, lost := b.rows.rowSync(d.uuid)
	switch {
	case s != nil && s.taken && synced:
		b.log.Printf("Envoy delivery %s, whose client saw its row, is taken: the journal holds its take", d.id)
		b.underRow(d).respond(nil)
	case s != nil && s.taken && b.journal.settledAcked(a):
		b.log.Printf("Envoy delivery %s, whose client saw its row, is taken: the journal holds its take and its client's durable ack of its settled line", d.id)
		b.underRow(d).respond(nil)
	case s != nil && s.refused > 0:
		b.log.Printf("Envoy delivery %s, whose client saw its row, is refused: the journal holds a refusal of its attempt", d.id)
		d.respond(errSeenRefused)
	case b.lostNow(a, lost):
		b.refuseUnsynced(d, unsyncedLost, false)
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

func (b *bridge) decideLate() {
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
		switch p := b.stopOf(a.UUID); {
		case written:
			b.log.Printf("Envoy delivery %s, which an owed mark keeps, is in the native transcript, so Claude Code took it: a settled line follows once its take is durable", a.ID)
			delete(b.handed, a.UUID)
			b.answerTaken(d, JournalEvidenceRow)
			b.resumeCancelled(p)
		case b.left[cmp.Or(b.rowUUIDs[a], a.UUID)]&(dropByHook|dropBlockedByHook) != 0:
			b.log.Printf("Envoy delivery %s, which an owed mark keeps, was dropped unrun by a UserPromptSubmit hook, so Claude Code did not take it: a refused line follows once its refusal is durable", a.ID)
			delete(b.handed, a.UUID)
			b.answerNotTaken(d, droppedByHook)
			b.resumeCancelled(p)
		}
	}
}

func (b *bridge) lateDropped(uuid string) []delivery {
	h := b.handed[uuid]
	if b.journal == nil || h == nil || h.stop == nil {
		return nil
	}
	var dropped []delivery
	for _, late := range b.journal.owedSends() {
		a := late.attempt
		if a.UUID != uuid || b.holdsDelivery(uuid) || b.decisionQueued(a) {
			continue
		}
		b.log.Printf("Envoy delivery %s, answered %s, was dropped unrun at a stop's cancel, so Claude Code did not take it: the stop's outcome decides it", a.ID, codeTranscriptUnread)
		dropped = append(dropped, delivery{id: a.ID, uuid: a.UUID, message: late.message, line: b.attempts[a].handover.Line, receipts: true, owned: true, mark: h.mark, row: h.row})
	}
	return dropped
}

func (b *bridge) holdsDelivery(uuid string) bool {
	same := func(d delivery) bool { return d.uuid == uuid }
	return b.recordingUUID == uuid || slices.ContainsFunc(b.queue, same) || slices.ContainsFunc(b.taking, same) ||
		slices.ContainsFunc(b.unechoed, same) || slices.ContainsFunc(b.pending, same) || slices.ContainsFunc(b.undecided, same) ||
		slices.ContainsFunc(b.settling, func(p *turnStop) bool { return slices.ContainsFunc(p.taking, same) }) || b.withholds(uuid)
}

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

type owedSend struct {
	attempt JournalAttempt
	message string
}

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
			if r.ReceiptRequired && r.DispatchMessageID != "" {
				s.message = r.DispatchMessageID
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

const receiptRehand = "rehand"

const rehandAckBound = 5 * time.Second

type rehandWait struct {
	attempt JournalAttempt
	row     string
	sent    map[*receiptsWatch]bool
	acked   bool
	bound   <-chan time.Time
}

func (b *bridge) seen(d delivery) bool {
	if _, wrote := b.wrote[d.row]; d.line != nil && d.row != "" && wrote {
		return true
	}
	_, wrote := b.wrote[d.uuid]
	return d.uuid != "" && wrote
}

type dropSigns uint8

const (
	dropCancelAnswered dropSigns = 1 << iota
	dropCancelledState
	dropPromptCheck
	dropByHook
	dropBlockedByHook
)

const lastingDrops = dropCancelAnswered | dropCancelledState | dropPromptCheck | dropByHook | dropBlockedByHook

func (b *bridge) leftQueue(uuid string, sign dropSigns) {
	if _, wrote := b.wrote[uuid]; !wrote {
		return
	}
	if b.left == nil {
		b.left = make(map[string]dropSigns)
	}
	b.left[uuid] |= sign
}

func (b *bridge) gone(d delivery) bool {
	return b.newestSigns(d)&lastingDrops != 0
}

func (b *bridge) newestSigns(d delivery) dropSigns {
	return b.left[cmp.Or(b.rowUUIDs[JournalAttempt{ID: d.id, UUID: d.uuid}], d.uuid)]
}

func (b *bridge) lastingDrop(d delivery) string {
	switch signs := b.newestSigns(d); {
	case signs&(dropByHook|dropBlockedByHook) != 0:
		return droppedByHook
	case signs&dropPromptCheck != 0:
		return droppedAtPromptCheck
	}
	return ""
}

func (b *bridge) announceRehand() {
	held := false
	for len(b.queue) > 0 && b.seen(b.queue[0]) && !b.gone(b.queue[0]) {
		d := b.queue[0]
		b.queue[0] = delivery{}
		b.queue = b.queue[1:]
		held = true
		b.awaitRead(d)
	}
	if held {
		b.holdBehind()
	}
	if len(b.queue) == 0 || !b.seen(b.queue[0]) {
		return
	}
	d := &b.queue[0]
	if _, wrote := b.wrote[d.row]; d.row == "" || wrote {
		old := d.row
		d.row = uuid.NewString()
		if !d.mark {
			b.log.Printf("Envoy delivery %s, whose line is not marked rehand_uuid and a line of whose uuid Claude Code dropped for good, goes to Claude Code again under row %s, which no client is told of", d.id, d.row)
		}
		if d.line != nil && old != "" {
			line, err := rowLine(d.line, d.row)
			if err != nil {
				b.log.Printf("could not move Envoy delivery %s's saved line to row %s: %v", d.id, d.row, err)
			} else {
				d.line = line
			}
		}
	}
	if !d.mark {
		return
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	w := b.rehanding
	if w == nil || w.attempt != a || w.row != d.row {
		w = &rehandWait{attempt: a, row: d.row, sent: make(map[*receiptsWatch]bool), bound: b.cfg.clock().After(rehandAckBound)}
		b.rehanding = w
		b.log.Printf("Envoy delivery %s, a line of whose uuid Claude Code has read, goes to Claude Code again under row %s once its client acknowledges that row", d.id, d.row)
	}
	if w.acked {
		return
	}
	line := receiptLine{Kind: receiptRehand, ID: a.ID, UUID: a.UUID, RowUUID: w.row}
	for c := range b.receiptConns {
		if c.rehand && !w.sent[c] && b.sendReceipt(c, line) {
			w.sent[c] = true
		}
	}
}

func (b *bridge) awaitRead(d delivery) {
	b.log.Printf("Envoy delivery %s is held undecided: the bridge wrote Claude Code a line of it that did not leave Claude Code's queue unrun and may still run, so nothing more of it is written, and later frames wait for its evidence for %v at most", d.id, unreadBound)
	if b.handed == nil {
		b.handed = make(map[string]*handedFrame)
	}
	h := b.handed[d.uuid]
	if h == nil {
		h = &handedFrame{row: b.rowUUIDs[JournalAttempt{ID: d.id, UUID: d.uuid}], mark: d.mark}
		b.handed[d.uuid] = h
	}
	h.handedAt = b.cfg.clock().Now()
	b.markUndecided(d.uuid, h)
	b.holdUndecided(d)
	b.readFromNow()
	b.rereadOwed()
}

func (b *bridge) awaitsRehand() bool {
	if len(b.queue) == 0 || !b.seen(b.queue[0]) || !b.queue[0].mark {
		return false
	}
	w, d := b.rehanding, b.queue[0]
	return w == nil || !w.acked || w.attempt != (JournalAttempt{ID: d.id, UUID: d.uuid}) || w.row != d.row
}

func (b *bridge) rehandAcked(a receiptAck) {
	w := b.rehanding
	if w == nil || w.acked || w.attempt != (JournalAttempt{ID: a.ID, UUID: a.UUID}) {
		return
	}
	w.acked, w.bound = true, nil
	b.log.Printf("the row %s of Envoy delivery %s is acknowledged: the frame goes to Claude Code under it in its order", w.row, a.ID)
	b.startQueued()
}

func (b *bridge) endLeftRehand() {
	if w := b.rehanding; w != nil && !b.waitsQueued(w.attempt) {
		b.rehanding = nil
	}
}

func (b *bridge) rehandBound() <-chan time.Time {
	if w := b.rehanding; w != nil && !w.acked {
		return w.bound
	}
	return nil
}

func (b *bridge) expireRehand() {
	w := b.rehanding
	w.bound = nil
	if len(b.queue) == 0 || !b.seen(b.queue[0]) || (JournalAttempt{ID: b.queue[0].id, UUID: b.queue[0].uuid}) != w.attempt {
		return
	}
	d := b.queue[0]
	b.log.Printf("no client acknowledged the row %s of Envoy delivery %s within %v: it is held undecided, unwritten, until a client acknowledges that row", w.row, d.id, rehandAckBound)
	b.hold(d, HeldUndecidedInput)
	if d.answer == nil {
		return
	}
	b.queue[0].answer, b.queue[0].owned = nil, true
	answered := false
	undecided := func() {
		if !answered {
			answered = true
			d.refuse(codeUndecided, "Claude Code read a line of this delivery's uuid, which it skips if it comes again, and the bridge hands it over again only once its client acknowledges the row id it goes under; it is not written yet, and this answer claims no take, no refusal and no write")
		}
	}
	b.record(&journalOp{records: []JournalRecord{markRecord(JournalUndecided, d)}, durable: undecided,
		unwritable: func(err error) bool {
			b.log.Printf("the undecided mark of Envoy delivery %s waits for the journal: %v", d.id, err)
			undecided()
			return true
		}})
}

func (b *bridge) underRow(d delivery) delivery {
	d.row = b.namedRow(JournalAttempt{ID: d.id, UUID: d.uuid})
	return d
}

func (b *bridge) namedRow(a JournalAttempt) string {
	if s := b.attempts[a]; s == nil || s.handover == nil || s.handover.DispatchMessageID == "" {
		return ""
	}
	return b.rowUUIDs[a]
}
