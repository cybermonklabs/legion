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

// A receipts connection is an inbox connection whose one opening line is
// {"kind":"receipts","id":"<id>"}, or {"kind":"receipts","id":"<id>","reads":["transcript_unread"]}
// from a client that reads transcript_unread lines: a client that marks its lines take_receipts
// opens it while it holds an attempt answered undecided, take_unrecorded or frame_unrecorded, and
// while it watches a person's Send answered codeTranscriptUnread. The bridge writes on it each
// settled or refused line, and where its opening line lists them each transcript_unread and taken
// line, the journal holds durable and the client has not acknowledged (Journal.Receipts), every one
// again on each new connection, and each new one as it becomes durable; the opening line gets no
// answer of its own. The client answers each with
// {"kind":"ack","id":"<delivery id>","uuid":"<attempt uuid>","of":"settled"|"refused"|"transcript_unread"|"taken","count":n},
// count only for a refused line, and the bridge journals the ack, which retires that line. A
// refused line of a stop's withdrawal says so ("withdrawn":true) and carries the stop's words as
// its error. A refused line of a marked line the bridge answered already and then found superseded
// carries the superseded answer's words as its error (refuseSuperseded), and one whose client
// reported that Dispatch refused its handoff record carries errHandoffRefused's words
// (refuseHandoff). A refused line of a frame Claude Code dropped for good names that drop
// ("drop":"hook"|"prompt_check"), as the answer to a line does (InboxAnswer.Drop), where its record
// names one.
//
// A settled line goes out only once a sync of the transcript covers its take's row, since Claude
// Code never syncs it and the client's receipt is its last record of the take (publishReceipts).
// A marked person's Send gets one for each take answered, also one answered taken because a sync
// already covered its row (settleSynced), but none for a line sent again once its client's ack of
// that take's settled line is durable. Its client posts the write receipt at that line or beside
// the Send's own row, which Claude Code reports to it only over its mod link.
// A take that owes one and whose row no sync covered gets a transcript_unread line,
// {"kind":"transcript_unread","id":"<delivery id>","uuid":"<attempt uuid>","error":"<why>"}, with
// which its client posts the not-yet-known reply: where no sync can cover the row any more, in
// place of the settled line, which never goes out; where none covered it within unreadBound of
// the take, ahead of the settled line, which goes out once one does (recordUnsynced); and at
// once where a restart keeps a take whose row the restored transcript lacks, which no sync of
// that start can cover, while its settled line stays owed to a later start whose repair writes
// the row (recordRowless). A client whose opening line does not list transcript_unread is sent no
// such line.
//
// A take that evidence other than its row, its echo or a result naming it alone, proves after its
// attempt was recorded unsynced (JournalLateTake), at the bound of its row's sync, say, gets a
// taken line,
// {"kind":"taken","id":"<delivery id>","uuid":"<attempt uuid>","taken":{"reason":"row_unsaved"}},
// with which its client posts the taken receipt over the not-yet-known reply: the attempt's
// transcript_unread answer or line carried the report the journal held when it went out
// (takenOf), so it told nothing of a take proved later. Only a client whose opening line lists
// taken, "reads":["transcript_unread","taken"], is sent one. Where a connection gets the attempt's
// transcript_unread line after the take, as on a reconnect before both lines' acks, that line
// carries the report too, since a line with none reads as the cannot-tell, which a take its echo or
// a result proves never shows; the client posts the report once. No taken line goes out once the
// attempt's settled line does, and the ack of that settled line retires it too: the written
// receipt the client posts there replaces the taken one.
//
// A marked person's Send the bridge wrote and answered codeTranscriptUnread at its bound keeps an
// owed mark (markUnread), as one a restart whose read failed keeps (recoverAttempt). The later
// take that decides it owes its client a settled line, and a later non-take a refused line: a read
// that finds its row (decideLate), a read after a UserPromptSubmit hook's drop of it (decideLate),
// Claude Code's drop of it unrun at a stop's own cancel (lateDropped), a restart's read, or a
// replay's own evidence. While such a mark waits, the bridge reads the transcript again on its
// clock (rereadOwed), so a session that reads it for nothing else still decides the Send.
//
// A line marked row_seen is a marked person's Send whose client recorded Claude Code's own row of
// it while no take of its line reached the client: the bridge that took the line ended before it
// answered, say. The bridge never hands such a line to Claude Code (answerSeen). Where nothing it
// holds decides it, the line keeps an owed mark of its own (oweSeen), and only a read that finds
// its row takes it, which owes its client a settled line as above.
//
// A client whose opening line also lists rehand, "reads":["transcript_unread","rehand"], marks
// each person's Send rehand_uuid and takes it handed over again under a row id of the bridge's
// own. Claude Code skips a stdin line whose uuid it has read, answering it with its echo alone,
// so a frame it dropped unrun at a stop's cancel, given back by a stop that did not take, goes to
// it again under a new row id, never its own uuid. Before the bridge writes it under that id, it
// writes {"kind":"rehand","id":"<delivery id>","uuid":"<attempt uuid>","row_uuid":"<row id>"} on
// each such connection and waits for {"kind":"ack","id":...,"uuid":...,"of":"rehand"}, which the
// client sends once it has saved the id, so every row under it reaches a client that maps it to its
// Send (announceRehand). That ack is not journaled: a later bridge's Claude Code has read no uuid,
// so it hands the frame over under the row its handover record names, which the client saved. The
// take of such a line names the row, on its answer {"id":...,"ok":true,"row_uuid":...} or its
// settled line {"kind":"settled","id":...,"uuid":...,"row_uuid":...}; every other line and ack
// stays keyed by the attempt's own uuid.
//
// A client whose opening line also lists handoff is written a handoff line before a Send marked
// handoff_record goes to Claude Code, and answers it with
// {"kind":"ack","id":...,"uuid":...,"of":"handoff"} once Dispatch holds the Send's handoff record,
// or, where Dispatch refuses that record for good, with
// {"kind":"ack","id":...,"uuid":...,"of":"handoff_refused"}, after which the line never goes to
// Claude Code (receiptHandoff, handoffRefused). Neither ack is journaled; the refusal the second
// makes is, where the line was answered already.

// receiptLine is one settled, refused, transcript_unread, taken or rehand line. A refused line
// names the lasting drop its refusal shows (Drop, InboxAnswer.Drop), where its record names one.
type receiptLine struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	UUID      string `json:"uuid"`
	Error     string `json:"error,omitempty"`
	Count     int    `json:"count,omitempty"`
	Withdrawn bool   `json:"withdrawn,omitempty"`
	RowUUID   string `json:"row_uuid,omitempty"`
	Drop      string `json:"drop,omitempty"`

	// Taken is, on a transcript_unread or taken line, the report of a take that evidence other than
	// its row proves (takenOf, JournalLateTake).
	Taken *takenReport `json:"taken,omitempty"`
}

// receiptAck is a client's acknowledgement of one receipt line.
type receiptAck struct {
	ID    string `json:"id"`
	UUID  string `json:"uuid"`
	Of    string `json:"of"`
	Count int    `json:"count"`
}

// receiptsWatch is one receipts connection: lines holds what the loop has for its writer, sent
// each receipt the loop has handed it, unsynced, taken, rehand and handoff whether its opening line
// lists transcript_unread, taken, rehand and handoff, and dropped is closed where its writer fell
// behind.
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

// refusedReason is the error a refused line carries: Claude Code ended the frame's turn before it
// checked its prompt, a positive non-take.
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

// addReceipts takes a new receipts connection and writes it every receipt the journal owes, and,
// where it reads rehand, the rehand line of the frame given back that waits for its row's ack.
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

// publishReceipts writes on each receipts connection each receipt the journal owes that it has
// not written there yet, a transcript_unread or taken line only where the connection reads it, and
// a settled line naming the row id of the bridge's own its take rests on, where it has one
// (rowUUIDs). A connection whose writer has fallen inboxPending lines behind is closed
// (sendReceipt); its client reconnects and is written every one again.
//
// A settled line goes out only once a sync of the transcript has covered its take's row
// (transcriptRows): a line whose row waits for its sync goes out once the sync counts it
// (changed), a line whose row no read has found yet has the transcript read for it
// (syncedTakeWaits), and a line whose row no sync can cover any more is never written: its take is
// recorded unsynced (recordUnsynced), whose transcript_unread line goes out in its place, once no
// echo of a take its row alone proves can come any more, and the take record of one that came is
// durable (lostNow). A taken line goes out only while its attempt's settled line does not
// (JournalLateTake), and the transcript_unread line of an attempt that owes one carries the report
// too, so no connection reads the cannot-tell ahead of it.
func (b *bridge) publishReceipts() {
	if b.journal == nil {
		return
	}
	unread := false
	var owed []JournalReceipt
	// settling is each attempt whose settled line goes out, and late each whose taken line does.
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
					// A newer take of the attempt rests on its row alone, but the late take's
					// evidence still proves the take.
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

// sendReceipt hands line to w's writer, and answers whether it could: a connection whose writer has
// fallen inboxPending lines behind is closed, and its client reconnects and is written every line
// again.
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

// awaitTake reports the attempt of d, a person's Send held for its row's sync (holdUnsynced), held
// awaiting_take: its take is durable and only its row's sync decides what its client is told. No
// session's count counts such a hold, so the session's report stays as it is. A hold of d already
// awaiting_take, as unhold leaves it at such a take, stands as it is.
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

// awaitSettled reports a, an attempt whose take owes its client a settled line that waits for its
// row's sync, held awaiting_take where this bridge holds no hold of it and holdsForSettled lets
// it: a Send answered before its take was decided (undecided, marked row_seen, or take_unrecorded
// where its take could not be recorded) waits as one held for its row's sync does (holdUnsynced).
func (b *bridge) awaitSettled(a JournalAttempt) {
	if b.cfg.Held == nil || !b.holdsForSettled(a) {
		return
	}
	if _, held := b.heldSends[a]; !held {
		b.awaitTake(b.heldDelivery(a))
	}
}

// holdsForSettled is whether a, whose take owes its client a settled line that waits for its row's
// sync, is held awaiting_take for it (awaitSettled): only once the restart has decided its
// attempts, whose report clears an earlier bridge's holds (reportRecovered), and not where its take
// is recorded unsynced, whose transcript_unread line told its client what it can.
func (b *bridge) holdsForSettled(a JournalAttempt) bool {
	s := b.attempts[a]
	return b.recovered && (s == nil || !s.unsynced)
}

// heldDelivery is a delivery of attempt a with the identities its hold is reported by: those of
// its handover or saved line, or, for a line that has neither, the message its mark carries: the
// owed mark of a line marked row_seen (oweSeen), or the undecided mark of a line that waited with a
// restart's owed attempts (holdWithOwed).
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

// endAwaitingTake clears the awaiting_take hold of attempt a (awaitTake) once its settled or
// transcript_unread line has gone out: its client has what decides it.
func (b *bridge) endAwaitingTake(a JournalAttempt) {
	if s, ok := b.heldSends[a]; ok && s.reason == HeldAwaitingTake {
		b.reportHeld(s, HeldNone)
		delete(b.heldSends, a)
	}
}

// unsyncedLost is why a take whose row no sync can cover any more is unsynced: its file's fsync
// failed below it, a failure the journal records bars it, a directory above its file failed, or
// its path names another file.
const unsyncedLost = "no sync of the transcript can cover its row"

// unsyncedRestored is why a take a restart keeps is unsynced where the restored transcript holds
// no row of it (recordRowless).
const unsyncedRestored = "the restored transcript holds no row of it, and no sync before the next start can cover one"

// lostNow is whether the take of a, whose row no sync can cover any more where lost, is answered
// and told so now (refuseUnsynced, recordUnsynced): no evidence apart from that row can still
// prove the take for its client, or the take is recorded unsynced already (awaitsEcho).
func (b *bridge) lostNow(a JournalAttempt, lost bool) bool {
	return lost && !b.awaitsEcho(a)
}

// recordUnsynced records that the take of a, which owes its client a settled line, has a row no
// sync covered (why), once for the attempt: the journal then owes a transcript_unread line, which
// goes out on each receipts connection that reads it (publishReceipts).
func (b *bridge) recordUnsynced(a JournalAttempt, why string) {
	s := b.stateOf(a)
	if s.unsynced {
		return
	}
	s.unsynced = true
	b.log.Printf("Envoy delivery %s is taken, but %s: a receipts connection that reads it is sent a %s line", a.ID, why, JournalAckUnsynced)
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalUnsynced, ID: a.ID, UUID: a.UUID, Reason: why}}, durable: func() {}, unwritable: keepTrying})
}

// recordUntold records that whether Claude Code took d, a marked person's Send whose frame went
// past its pass bound undecided (tellUntold), cannot be told, once for its attempt: its owed mark,
// which a Send answered transcript_unread keeps (markUnread), so a later refusal of it is the
// final word to its client and no later start hands it over again (recoverAttempt), and an
// unsynced record, whose transcript_unread line goes out on each receipts connection that reads
// it (publishReceipts) and stays owed until its client acknowledges it. Neither is a take.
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

// syncedTakeWaits is whether a person's Send held for its row's sync (holdUnsynced, awaitRow), or a
// settled line the journal owes (publishReceipts), waits for a read to find its row or a sync to
// cover it.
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

// syncWait is a person's Send whose take is durable and whose row no sync covered when it was
// answered (holdUnsynced): held once its client has its answer, which waits for its owed mark;
// bound passes unreadBound after the take, and is nil once it has passed.
type syncWait struct {
	d     delivery
	held  bool
	bound <-chan time.Time
}

func (w *syncWait) attempt() JournalAttempt { return JournalAttempt{ID: w.d.id, UUID: w.d.uuid} }

// answerSynced answers d, whose take is durable, taken. A person's Send whose client takes
// receipts is answered so only where a sync covers the row its take rests on (rowOf,
// transcriptRows): Claude Code never syncs its transcript, and that client keeps the take as its
// final record, so a take answered before the sync could outlive the row a machine crash drops.
// That answer waits for the owed mark that makes the take owe its client a settled line
// (settleSynced). It is answered transcript_unread where no sync can cover that row
// (refuseUnsynced), as is an attempt an earlier bridge handed over whose row the restart's read did
// not find: the Claude Code that took it is gone, so no later row of it comes. Otherwise it is held
// until a sync covers the row (holdUnsynced), as is a take its row alone proves whose echo can
// still come, or whose echo's take record is not durable yet, unless the take is recorded unsynced
// already (lostNow), until that record or its step's end has its transcript_unread line sent.
// A line of an attempt whose settled line its client acknowledged durably since the attempt's
// newest handover (Journal.settledAcked) is answered taken from that record at once, with no owed
// mark: the settled line went out once a sync covered the row, and a second one would settle the
// Send twice. Every other delivery is answered taken at once. A taken answer names the row id of
// the bridge's own the attempt went to Claude Code under, where it has one (underRow).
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

// settledAwaitsSync is whether the durable take of d owes its client a settled line that waits for
// its row's sync, for which its attempt is held awaiting_take until that line goes out: no sync
// covers the row yet, though one still can, or the take waits until the take record of its echo,
// or of a result naming it alone, is durable (lostNow), and the line is owed by an answer of d's
// attempt that answerSynced gives take_unrecorded (holdUnsynced): d's own, another delivery's
// decided with it (answering, unhold), or one that already holds the attempt for its row's sync
// (syncWaits). Or, where holdsForSettled lets that hold be, it is owed by d's answer given already
// (owed) or by the journal, as for a Send answered before its take (awaitSettled).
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

// restartFoundNoRow is whether a, a take an earlier bridge recorded, has no row the restart's read
// of the transcript found (found), so its row will never be synced (answerSynced).
func (b *bridge) restartFoundNoRow(a JournalAttempt, found bool) bool {
	s := b.attempts[a]
	return !found && s != nil && s.earlier && s.outcome == recoveredTaken
}

// settledAcked is whether the journal holds a durable ack of a's settled line after a's newest
// handover record: a replay's handover starts a take that owes a line of its own. An ack the store
// has not confirmed counts for nothing, since a later bridge may start from the store without it.
// A rewrite that drops the handover and take of a keeps the ack, in the newest transcript_read
// record it keeps where it keeps one, while Envoy may still bring a's frame again (keptJournal).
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

// owedSettled is the owed mark that makes the take of d, a person's Send whose client takes
// receipts, owe that client a settled line. The take may have no handover record in this journal
// (a Send taken by its row, or one whose handover a rewrite dropped), so the mark carries what makes
// the line owed itself.
func owedSettled(d delivery) JournalRecord {
	mark := markRecord(JournalOwed, d)
	mark.DispatchMessageID, mark.ReceiptRequired = d.message, true
	return mark
}

// settleSynced answers d taken, a person's Send whose client takes receipts and whose row a sync
// covered by its take, once the owed mark that makes the journal owe its client a settled line,
// also to a later bridge, is durable; the line then goes out at once (publishReceipts). That client
// posts the Send's write receipt at the line or beside the Send's own row, which Claude Code
// reports to it only over its mod link. The answer waits for the mark, or for the mark's first
// failure, after which the mark is tried again.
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

// syncAnswered is whether d's answer of its take waits on its row's sync (answerSynced): d is a
// person's Send whose client takes receipts and waits for that answer. Until its take is answered,
// a rewrite does not settle it (transcriptRows.pin), since holdUnsynced or settleSynced may still
// mark it.
func syncAnswered(d delivery) bool {
	return d.receipts && d.message != "" && d.answer != nil
}

// holdUnsynced answers d, a person's Send whose take is durable and whose row no sync covers yet,
// codeTakeUnrecorded, which its client holds until a receipts line decides it: its client writes
// its lines in order and waits for each answer, so an answer that waited for the fsync would hold
// every later line of that client. Its settled line goes out once a sync covers the row
// (publishReceipts); where none can any more, its take is recorded unsynced, whose
// transcript_unread line goes out in its place, once no echo can still come and the take record of
// one that came is durable (lostNow). The answer waits for d's owed mark, which makes the journal
// owe that line, also to a later bridge, or for the mark's first failure, after which the mark is
// tried again. Where no sync covers the row within unreadBound of the take, its take is recorded
// unsynced, and its settled line still goes out once one does (expireSyncWait). Until its settled
// or transcript_unread line goes out, its attempt is reported held awaiting_take, which Dispatch
// shows as the waiting line alone and counts in no session's holds (endAwaitingTake).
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

// heldUnsynced answers w's Send codeTakeUnrecorded, unless it is answered already.
func (b *bridge) heldUnsynced(w *syncWait) {
	if w.held {
		return
	}
	w.held = true
	w.d.refuse(codeTakeUnrecorded, "Claude Code took this Send and the bridge recorded its take, but no sync of the transcript covers its row yet; it is not written again, and a settled line follows once one does, or a transcript_unread line once none can")
	b.endSyncWaits()
}

// endSyncWaits drops each Send of syncWaits whose client has its answer and whose row a sync has
// covered, no sync can cover any more, or whose bound has passed.
func (b *bridge) endSyncWaits() {
	b.syncWaits = slices.DeleteFunc(b.syncWaits, func(w *syncWait) bool {
		synced, _, lost := b.rows.rowSync(b.rowOf(w.attempt()))
		return w.held && (synced || lost || w.bound == nil)
	})
}

// syncBound is the bound of the oldest Send of syncWaits whose bound has not passed, nil where
// none has one.
func (b *bridge) syncBound() <-chan time.Time {
	for _, w := range b.syncWaits {
		if w.bound != nil {
			return w.bound
		}
	}
	return nil
}

// expireSyncWait passes the bound of the oldest Send of syncWaits that has one: its take, where no
// sync has covered its row, is recorded unsynced (recordUnsynced).
func (b *bridge) expireSyncWait() {
	w := b.syncWaits[slices.IndexFunc(b.syncWaits, func(w *syncWait) bool { return w.bound != nil })]
	w.bound = nil
	if synced, _, lost := b.rows.rowSync(b.rowOf(w.attempt())); !synced && !lost {
		b.recordUnsynced(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}, fmt.Sprintf("no sync of the transcript covered its row within %v of its take", unreadBound))
	}
	b.endSyncWaits()
}

// refuseUnsynced answers d, a person's Send whose take is durable and whose row no sync covers
// (why), codeTranscriptUnread: whether Claude Code's record of it survives a crash is unknown.
// Where its owed mark has its take owe its client a settled line (owe), the answer says that line
// follows once a sync covers the row (publishReceipts). The answer carries the report of the take
// where evidence other than its row proves it (takenOf).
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

// acknowledged journals a client's ack of a receipt line, which retires it once durable. An ack of
// a rehand or handoff line lets the frame it names go to Claude Code (rehandAcked, handoffAcked),
// and an ack of handoff_refused refuses it (handoffRefused); none of them is journaled.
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
// decides it (answeredFromJournal): taken on its row, or as the frame the restart replays once on
// complete context loss (replayBar), where a read that succeeded finds no row; until the restart
// has decided it, and while its read fails, the line is owed (oweSeen), and that decision answers
// it. A frame of its UUID this bridge holds answers it as that frame is decided, as it answers a
// client's resubmission of a frame it holds (answeredNatively, joinHeld), and a row of its UUID in
// the loaded snapshot of the transcript answers it taken once that take is durable (answerTaken).
// With none of these, it is owed until a read finds its row (oweSeen). A take is answered at once
// only where a sync has covered its row, or where its client's ack of its settled line is durable
// since the attempt's newest handover (Journal.settledAcked), which owes it no second one; a line
// whose row no sync can cover any more is answered transcript_unread (refuseUnsynced), unless the
// take its row alone proves waits until the take record of its echo, or of a result naming it
// alone, is durable (lostNow); otherwise the line is owed, and its settled line follows once a
// sync has covered the row, or its transcript_unread line once none can (publishReceipts).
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

// decideLate decides each person's Send an owed mark keeps that no take or refused record answers
// (Journal.owedSends) and nothing else of the bridge holds (holdsDelivery, decisionQueued), at the
// end of a read that succeeded. Where the loaded snapshot records its row, its take, once durable,
// ends its hold and sends its settled line (answerTaken). Where it records none, and a
// UserPromptSubmit hook took the newest line of it the bridge wrote out of Claude Code's queue
// unrun, by the transcript's removal of that line or a block of it at its own turn's start
// (dropByHook, dropBlockedByHook), Claude Code never runs that line in this process
// (lastingDrops): the Send is not taken, and its refusal, naming the hook's drop, sends its refused
// line once durable (answerNotTaken). This bridge hands it over no more, since its client, told
// that whether it arrived cannot be told, is then told the session never took it, and its person
// may send it again.
//
// Nothing else here refuses one. The absence of its row proves no non-take: the row can come later,
// and a fold carries a Send with no row of its own. Nor does a final state of its own alone, started
// or not. The capture's witness that no model answered after its hand-over would prove one only
// once the Claude Code it went to is gone, since a live Claude Code may still hold the frame queued,
// and it needs the sidechain files no read here reads (absenceUnproved). So the bridge, which may
// refuse by the witness but need not, never does: such a Send stays owed until its row, a hook's
// drop, a stop's cancel drop (lateDropped), which its stop's outcome decides, or the next restart
// decides it (recoverAttempt), however many reads find no row (rereadOwed).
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

// lateDropped is the owed Send of the frame uuid, one an owed mark keeps that no take or refused
// record answers and nothing else of the bridge holds, with its exact frame, which Claude Code
// dropped unrun at a stop's own cancel (withdrawCancelled): its word that the frame never ran. The
// stop holds it as it holds each line of a frame it cancelled, until its outcome: where it took, it
// records the withdrawal of the Send's message, so no later restart hands it over again after its
// client was told to send it again, and its refusal with the stop's words, whose refused line says
// the stop withdrew it, as a restart's withdrawal of a Send a stop targeted records
// (withdrawStopped); where it did not, the frame goes back to the queue (giveBack).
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

// receiptRehand is the kind of the receipts line that announces a row id of the bridge's own, the
// word a receipts opening line lists to read it, and the line an ack of it names.
const receiptRehand = "rehand"

// rehandAckBound bounds the wait for a client's ack of a rehand line: the plugin saves the row id in
// its turn file and acknowledges at once, so a wait past it is a plugin that is not there.
const rehandAckBound = 5 * time.Second

// rehandWait is the announcement of the frame at the queue's head that goes to Claude Code again
// under a row id of the bridge's own: the attempt and row it names, each receipts connection it
// went out on, whether a client acknowledged it, and the bound of the wait for that, nil once it
// passed.
type rehandWait struct {
	attempt JournalAttempt
	row     string
	sent    map[*receiptsWatch]bool
	acked   bool
	bound   <-chan time.Time
}

// seen is whether the bridge wrote this Claude Code a line of d's uuid, or of the row id its saved
// line carries, under which the next write of that line would go (wrote). Claude Code skips such
// a line if it comes again, answering it with its echo alone, and runs the first one unless it
// dropped it, so nothing of d is written under that uuid again (announceRehand).
func (b *bridge) seen(d delivery) bool {
	if _, wrote := b.wrote[d.row]; d.line != nil && d.row != "" && wrote {
		return true
	}
	_, wrote := b.wrote[d.uuid]
	return d.uuid != "" && wrote
}

// dropSigns is what Claude Code showed of a line the bridge wrote it leaving its queue unrun, a bit
// for each kind of sign.
type dropSigns uint8

const (
	// dropCancelAnswered is a cancel of the line Claude Code answered cancelled.
	dropCancelAnswered dropSigns = 1 << iota
	// dropCancelledState is a cancelled state of the line before any started one.
	dropCancelledState
	// dropPromptCheck is a result that names the line with no turn and a prompt_check error.
	dropPromptCheck
	// dropByHook is the transcript's removal of the line from Claude Code's queue by a
	// UserPromptSubmit hook (queue-operation remove, dropped_by_hook).
	dropByHook
	// dropBlockedByHook is a UserPromptSubmit hook's block of the line at its own turn's start: a
	// block notice (prompt_submit_outcome blocked_by_hook, the prompt not kept) and then a success
	// result naming the line alone with no turn, which Claude Code writes with no removal row.
	dropBlockedByHook
)

// lastingDrops is the signs after which Claude Code never runs the line in this process, so a
// row id of the bridge's own cannot make its delivery run twice (gone). A cancel answered
// cancelled and a cancelled state before any start are Claude Code's dequeue drop and cancel,
// which leave the line nowhere to run from (Claude Code 2.1.310's and 2.1.311's code, and runs of
// both). Claude Code never ran a frame again after a prompt_check result naming it (0 of 24
// repeats), a hook's drop of it (0 of 12) or a hook's block of it at its turn's start (0 of 18), on
// both pins, without the bridge and through it.
const lastingDrops = dropCancelAnswered | dropCancelledState | dropPromptCheck | dropByHook | dropBlockedByHook

// leftQueue keeps sign, that the line of uuid, a uuid the bridge wrote this Claude Code as the line
// carried it, left Claude Code's queue unrun.
func (b *bridge) leftQueue(uuid string, sign dropSigns) {
	if _, wrote := b.wrote[uuid]; !wrote {
		return
	}
	if b.left == nil {
		b.left = make(map[string]dropSigns)
	}
	b.left[uuid] |= sign
}

// gone is whether the newest line the bridge wrote this Claude Code of d's attempt, under d's own
// uuid or the row id that line carried, left Claude Code's queue for good (lastingDrops).
func (b *bridge) gone(d delivery) bool {
	return b.newestSigns(d)&lastingDrops != 0
}

// newestSigns is what Claude Code showed of the newest line the bridge wrote it of d's attempt
// leaving its queue unrun (gone).
func (b *bridge) newestSigns(d delivery) dropSigns {
	return b.left[cmp.Or(b.rowUUIDs[JournalAttempt{ID: d.id, UUID: d.uuid}], d.uuid)]
}

// lastingDrop names, as an answer does (InboxAnswer.Drop), the drop Claude Code showed of the
// newest line of d's attempt that counts toward a give-up: a hook's removal or block of it, or a
// prompt_check result naming it. It is "" where Claude Code showed none, or only a cancel's drop,
// which follows a person's Stop.
func (b *bridge) lastingDrop(d delivery) string {
	switch signs := b.newestSigns(d); {
	case signs&(dropByHook|dropBlockedByHook) != 0:
		return droppedByHook
	case signs&dropPromptCheck != 0:
		return droppedAtPromptCheck
	}
	return ""
}

// announceRehand takes the seen deliveries at the queue's head (seen): a frame Claude Code dropped
// unrun at the cancel of a stop that did not take (giveBack), Envoy's redelivery of a line answered
// not taken (answerNotTaken, answerUnechoed, unstopped), a line of claude-envoy 7.3.0 to 10.0.6
// the bridge hands over once more (offerAgain), or a line refused at its bound that it writes once
// more (answerUnechoed). A new row id is safe only where Claude Code can no longer take the line
// it has: once a line is in its stdin it reads it, unless it dies, and runs it, unless it drops
// it; a turn an interrupt ended may even put its input back to run again.
//
//   - Where that line did not leave Claude Code's queue unrun (gone), it may still run: nothing
//     more of d is written, and d waits for that line's evidence, held undecided (awaitRead).
//   - Where it left it and d's line is not marked rehand_uuid, d goes to Claude Code again under
//     a new row id of the bridge's own with no announcement: such a client never acknowledges a
//     rehand line, and keys nothing by the line's uuid. claude-envoy 7.3.0 to 10.0.6 link a
//     person's row by its words and no card's row, and answer a line by its id; the current
//     claude-envoy marks every person's Send, so its unmarked line is an agent's message or a
//     relay's notice, whose answer and receipts lines name its own uuid alone (namedRow).
//   - Where it left it and d's line is marked, d goes to Claude Code again under a row id of the
//     bridge's own: a new id where it has none or Claude Code read a line under the one it has. The
//     bridge writes the rehand line on each receipts connection that reads rehand and has not had
//     it, until a client acknowledges it (rehandAcked). Until then the frame, and so the queue
//     behind it, waits (sendable). The wait is bounded (expireRehand), and a connection that opens
//     after the bound gets the line all the same (addReceipts): the frame goes on its ack, in its
//     order.
//
// Either row id goes in the handover record (row_uuid), so the readers and a restart read it as
// d's attempt's (relate).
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
		// A saved line under the old row, as a restart's replay holds it, carries that row, not
		// d's uuid, so sendNext would write it under the row Claude Code read.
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

// awaitRead holds d, a seen delivery whose newest line did not leave Claude Code's queue unrun
// (gone), undecided: that line may still be in Claude Code's stdin, or queued there, and run, so
// nothing more of d is written. d is that line's delivery again, its frame undecided, with no final
// state, so the evidence rule decides it as it decides any undecided frame, by an echo after a
// started state, the line's row or a result naming it alone, and every later frame waits for that
// (framesHold) until its pass bound (passUndecided), or for the next start, which decides it from
// the restored transcript.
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
	// Later frames wait unreadBound from this offer, which writes nothing (markUndecided).
	h.handedAt = b.cfg.clock().Now()
	b.markUndecided(d.uuid, h)
	b.holdUndecided(d)
	b.readFromNow()
	b.rereadOwed()
}

// awaitsRehand is whether the delivery at the queue's head is a seen one whose row no client has
// acknowledged yet (announceRehand); a line not marked rehand_uuid waits for no client.
func (b *bridge) awaitsRehand() bool {
	if len(b.queue) == 0 || !b.seen(b.queue[0]) || !b.queue[0].mark {
		return false
	}
	w, d := b.rehanding, b.queue[0]
	return w == nil || !w.acked || w.attempt != (JournalAttempt{ID: d.id, UUID: d.uuid}) || w.row != d.row
}

// rehandAcked takes a client's ack of the rehand line announced: the client holds the row, so the
// frame may go to Claude Code under it, in its order.
func (b *bridge) rehandAcked(a receiptAck) {
	w := b.rehanding
	if w == nil || w.acked || w.attempt != (JournalAttempt{ID: a.ID, UUID: a.UUID}) {
		return
	}
	w.acked, w.bound = true, nil
	b.log.Printf("the row %s of Envoy delivery %s is acknowledged: the frame goes to Claude Code under it in its order", w.row, a.ID)
	b.startQueued()
}

// endLeftRehand ends the announcement of a frame whose attempt no longer waits in the queue, as a
// Stop's withdrawal, a refused handoff record or an answer from the transcript or the journal takes
// it out. untakenAhead reads an announcement as a frame the queue still waits on, so one that
// outlived its frame would hold each later Send behind_undecided. One a Stop has taken out and may
// give back stays (waitsQueued): its client's ack of the row still holds when it comes back.
func (b *bridge) endLeftRehand() {
	if w := b.rehanding; w != nil && !b.waitsQueued(w.attempt) {
		b.rehanding = nil
	}
}

// rehandBound is the bound of the wait for a client's ack of the frame announced, nil where none
// waits.
func (b *bridge) rehandBound() <-chan time.Time {
	if w := b.rehanding; w != nil && !w.acked {
		return w.bound
	}
	return nil
}

// expireRehand passes the bound of the wait for the ack of the frame announced: no client
// acknowledged its row within rehandAckBound. The frame is held as any undecided input is, its line,
// where an answer is still owed, answered undecided once its undecided mark is durable, so its take
// or refusal owes its client a settled or refused line. It stays at the queue's head, unwritten,
// with the queue behind it, and goes to Claude Code once a client acknowledges its row
// (announceRehand); nothing waits for the next start.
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

// underRow is d naming, for its take's answer, the row id of the bridge's own its attempt went to
// Claude Code under (namedRow).
func (b *bridge) underRow(d delivery) delivery {
	d.row = b.namedRow(JournalAttempt{ID: d.id, UUID: d.uuid})
	return d
}

// namedRow is the row id of the bridge's own that attempt a went to Claude Code under, where a's
// newest handover names a Dispatch message, and "" otherwise. A client that marks rehand_uuid was
// told of the row (announceRehand); claude-envoy 7.3.0 to 10.0.6, which mark none, read no
// row_uuid; the current claude-envoy's agent's message names no Dispatch message and goes under a
// row id no client is told of, so its answer and receipts lines name its own uuid alone.
func (b *bridge) namedRow(a JournalAttempt) string {
	if s := b.attempts[a]; s == nil || s.handover == nil || s.handover.DispatchMessageID == "" {
		return ""
	}
	return b.rowUUIDs[a]
}
