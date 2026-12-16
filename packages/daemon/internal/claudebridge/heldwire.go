package claudebridge

import "slices"

// The bridge reports held Sends through heldreport.go. It clears an attempt only after durable
// positive take evidence, or where another attempt of its message supersedes its line, which is
// never written (supersede); other final answers retire the local count and leave Dispatch to clear
// the attempt in its settlement transaction. An undecided answer keeps both holds, and so does a
// non-take of a frame the bridge hands over once more (answerNotTaken), whose later take clears
// the hold reported before it. Config.Held nil reports nothing.

// heldLine keeps a held frame's reason and optional Dispatch report target.
type heldLine struct {
	attempt   HeldAttempt
	byAttempt bool
	message   string
	reason    HeldReason
}

// Agent frames count toward the session backlog but have no Dispatch message target.
func heldTarget(d delivery) (heldLine, bool) {
	if d.uuid == "" {
		return heldLine{}, false
	}
	if a, ok := heldAttemptOf(d.uuid, d.legacy, d.message); ok {
		return heldLine{attempt: a, byAttempt: true}, true
	}
	return heldLine{message: d.message}, true
}

func (b *bridge) reportHeld(s heldLine, reason HeldReason) {
	if s.byAttempt {
		b.cfg.Held.Attempt(s.attempt, reason)
		return
	}
	if s.message != "" {
		b.cfg.Held.Message(s.message, reason)
	}
}

// hold reports d held for reason, and the session's count where it changes.
func (b *bridge) hold(d delivery, reason HeldReason) {
	if b.cfg.Held == nil {
		return
	}
	s, ok := heldTarget(d)
	if !ok {
		return
	}
	key := JournalAttempt{ID: d.id, UUID: d.uuid}
	if held, ok := b.heldSends[key]; ok && held.reason == reason {
		return
	}
	if b.heldSends == nil {
		b.heldSends = make(map[JournalAttempt]heldLine)
	}
	s.reason = reason
	b.heldSends[key] = s
	b.reportHeld(s, reason)
	b.reportSession()
}

// unhold ends d's hold, d's take being durable, and re-reports the frames that waited behind it
// (reportAwaitingTake). A person's Send whose client takes no receipts keeps its hold until a sync
// covers its row (awaitRow).
func (b *bridge) unhold(d delivery) {
	if b.cfg.Held == nil {
		return
	}
	if s, ok := b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}]; ok && !b.awaitRow(d) {
		b.reportHeld(s, HeldNone)
		b.retireHeld(d)
	}
	b.reportAwaitingTake()
}

// unmarkedSend is whether d is a line of a person's Send whose client takes no receipts. Such a
// client accepts the Send at Dispatch before it writes the line and posts no written receipt, so
// Dispatch shows the Send delivered from that acceptance on, unless the bridge reports it held.
func unmarkedSend(d delivery) bool {
	return d.message != "" && !d.receipts
}

// holdUnmarked reports d held awaiting_take where d is a line unmarkedSend names that the bridge
// holds for no reason yet: it waits in the bridge's queue, behind a running turn at most, or has
// been handed over, and only its durable take ends that hold (unhold). awaiting_take shows the
// waiting line alone and leaves the session's count as it is.
func (b *bridge) holdUnmarked(d delivery) {
	if !unmarkedSend(d) {
		return
	}
	if _, held := b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}]; !held {
		b.hold(d, HeldAwaitingTake)
	}
}

// holdUnmarkedQueue holds each queued line holdUnmarked holds, once a loaded snapshot of the
// transcript has decided the queue: before that, the snapshot may answer a line from the
// transcript with no handover, superseded among them, and no take would clear its hold. While a
// frame holds the queue the lines wait behind it instead (holdBehind).
func (b *bridge) holdUnmarkedQueue() {
	if b.cfg.Held == nil || b.native == nil || b.framesHold() {
		return
	}
	for _, d := range b.queue {
		b.holdUnmarked(d)
	}
}

// awaitRow keeps d, a line unmarkedSend names whose take is durable, held awaiting_take until a
// sync covers the row its take rests on (rowOf), and answers whether it does: its client posts no
// written receipt, so only that hold keeps the Send from reading delivered while Claude Code's
// record of it may still be lost. A row no sync can cover any more keeps the hold for Dispatch's
// settlement, as does the missing row of a take an earlier bridge handed over, since the Claude
// Code that took it is gone; any other is read for until a read finds it (rereadOwed), and its
// sync ends the hold (endRowWaits).
func (b *bridge) awaitRow(d delivery) bool {
	if !unmarkedSend(d) {
		return false
	}
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	synced, found, lost := b.rows.rowSync(b.rowOf(a))
	if synced {
		return false
	}
	b.hold(d, HeldAwaitingTake)
	if s := b.attempts[a]; lost || !found && s != nil && s.earlier {
		return true
	}
	if !slices.ContainsFunc(b.rowWaits, func(w rowWait) bool { return w.d.id == d.id && w.d.uuid == d.uuid }) {
		b.rowWaits = append(b.rowWaits, rowWait{d: d})
	}
	if !found {
		b.readFromNow()
	}
	b.rereadOwed()
	return true
}

// rowWait is a Send of rowWaits. from is, for a take an earlier bridge recorded, the number of the
// first read of the transcript that starts after this bridge began to wait for its row, and 0 for a
// take of this bridge's.
type rowWait struct {
	d    delivery
	from uint64
}

// awaitRecoveredRow keeps the hold of d, attempt a of a client that takes no receipts, whose take an
// earlier bridge recorded, until a sync covers the row that take rests on, as awaitRow keeps the
// hold of a take of this bridge's, and answers whether it does. It reports nothing: the hold that
// bridge left stands until then. A row no sync can cover any more keeps it for Dispatch's
// settlement, as does a row the first read since the restart does not find (missedRows), since the
// Claude Code that took it is gone.
func (b *bridge) awaitRecoveredRow(a JournalAttempt, d delivery, target heldLine) bool {
	if !unmarkedSend(d) {
		return false
	}
	synced, found, lost := b.rows.rowSync(b.rowOf(a))
	if synced {
		return false
	}
	if b.heldSends == nil {
		b.heldSends = make(map[JournalAttempt]heldLine)
	}
	target.reason = HeldAwaitingTake
	b.heldSends[a] = target
	if lost || slices.ContainsFunc(b.rowWaits, func(w rowWait) bool { return w.d.id == a.ID && w.d.uuid == a.UUID }) {
		return true
	}
	from := b.reads + 1
	if found {
		from = 0
	}
	b.rowWaits = append(b.rowWaits, rowWait{d: d, from: from})
	if !found {
		b.readFromNow()
	}
	b.rereadOwed()
	return true
}

// endRowWaits ends the hold of each Send of rowWaits whose row a sync has covered, and stops
// waiting for each whose row no sync can cover any more, which keeps its hold.
func (b *bridge) endRowWaits() {
	b.rowWaits = slices.DeleteFunc(b.rowWaits, func(w rowWait) bool {
		synced, _, lost := b.rows.rowSync(b.rowOf(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}))
		if synced {
			b.dropHold(w.d)
		}
		return synced || lost
	})
}

// missedRows stops waiting for the row of each take an earlier bridge recorded that read, a read of
// the transcript that succeeded and started after the wait began, did not find: no later row of it
// comes, so its hold stays for Dispatch's settlement.
func (b *bridge) missedRows(read uint64) {
	b.rowWaits = slices.DeleteFunc(b.rowWaits, func(w rowWait) bool {
		synced, found, lost := b.rows.rowSync(b.rowOf(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}))
		return w.from != 0 && read >= w.from && !synced && !found && !lost
	})
}

// dropHold ends d's hold where the bridge reported one, for a frame it no longer holds undecided
// and that goes on as any frame does, so neither Dispatch nor the session's count keeps it.
func (b *bridge) dropHold(d delivery) {
	if s, ok := b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}]; ok {
		b.reportHeld(s, HeldNone)
		b.retireHeld(d)
	}
}

// reportAwaitingTake re-reports each frame held behind an undecided input once no frame holds the
// queue any more: it now waits behind a running turn in the bridge's own queue, which
// HeldAwaitingTake says in place of the stale HeldBehindUndecided, and it leaves the session's
// count (sessionHolds). Its own take still clears it (unhold).
func (b *bridge) reportAwaitingTake() {
	if b.framesHold() {
		return
	}
	moved := false
	for key, s := range b.heldSends {
		if s.reason != HeldBehindUndecided {
			continue
		}
		s.reason = HeldAwaitingTake
		b.heldSends[key] = s
		b.reportHeld(s, HeldAwaitingTake)
		moved = true
	}
	if moved {
		b.reportSession()
	}
}

// endUnsavedHolds re-reports, once the journal records again after an outage (journaled), each
// hold the outage left record_unsaved as the hold its frame has now: a frame in the bridge's queue
// while a frame Claude Code may still hold keeps that queue waits behind it, HeldBehindUndecided,
// and any other, a kept frame no frame holds back or a marked person's Send refused
// frame_unrecorded that its client has not offered again, waits for its own durable take,
// HeldAwaitingTake, which only that take ends (unhold). The hold is never dropped there: a line
// whose client takes no receipts would read delivered before its take.
func (b *bridge) endUnsavedHolds() {
	if b.cfg.Held == nil {
		return
	}
	behind := b.framesHold()
	moved := false
	for key, s := range b.heldSends {
		if s.reason != HeldRecordUnsaved {
			continue
		}
		s.reason = HeldAwaitingTake
		if behind && slices.ContainsFunc(b.queue, func(q delivery) bool { return q.id == key.ID && q.uuid == key.UUID }) {
			s.reason = HeldBehindUndecided
		}
		b.heldSends[key] = s
		b.reportHeld(s, s.reason)
		moved = true
	}
	if moved {
		b.reportSession()
	}
}

// retireHeld removes d from this process's active count without clearing its Dispatch attempt.
func (b *bridge) retireHeld(d delivery) {
	if b.cfg.Held == nil {
		return
	}
	key := JournalAttempt{ID: d.id, UUID: d.uuid}
	if _, ok := b.heldSends[key]; !ok {
		return
	}
	delete(b.heldSends, key)
	b.reportSession()
}

// retireUnread retires d's local hold as retireHeld does, unless d holds the undecided input: an
// answer that no read of the transcript decided it ends only the transport wait, and Claude Code
// may still have d, so d stays one of the session's held identities.
func (b *bridge) retireUnread(d delivery) {
	if b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}].reason == HeldUndecidedInput {
		return
	}
	b.retireHeld(d)
}

// holdBehind counts every queued frame, including agents, while Claude Code may still hold one,
// and saves each line whose client waits on it with every later delivery (saveBehind).
func (b *bridge) holdBehind() {
	if !b.framesHold() {
		return
	}
	for i := range b.queue {
		b.saveBehind(&b.queue[i])
		b.hold(b.queue[i], HeldBehindUndecided)
	}
}

// reportSession combines delivery and blocked-output identities without issuing attempt reports.
// Once endHeld has set the count to 0 it reports nothing.
func (b *bridge) reportSession() {
	if b.heldEnded {
		return
	}
	count, reason := b.sessionHolds()
	if b.heldReported && count == b.heldCount && reason == b.heldReason {
		return
	}
	b.heldReported, b.heldCount, b.heldReason = true, count, reason
	if reason == HeldRecordUnsaved {
		return
	}
	b.cfg.Held.Session(count, reason)
}

// endHeld sets the session's held count to 0, once, when Claude Code has ended: no process of
// the session holds a Send any more. It clears no attempt's hold: a take made durable after it
// still clears its own (unhold), and every other remains in Dispatch for settlement or positive
// take evidence from a later bridge.
func (b *bridge) endHeld() {
	if b.cfg.Held == nil || b.heldEnded {
		return
	}
	b.heldEnded = true
	b.cfg.Held.Session(0, HeldNone)
}

// closeHeld closes the reporter as Run returns, after endHeld where Claude Code's end did not run
// it: told to stop, within what is left of the bridge's stop bound (exitBound), which the shim's
// kill follows; otherwise within heldCloseTimeout.
func (b *bridge) closeHeld() {
	if b.cfg.Held == nil {
		return
	}
	b.endHeld()
	bound := b.exitBound
	if bound == nil {
		bound = b.cfg.clock().After(heldCloseTimeout)
	}
	b.cfg.Held.Close(bound)
}

// Recovery restores unresolved frames to the session count even without a Dispatch target.
// Only a durable positive take clears a person's attempt: an earlier attempt's take clears any hold
// an earlier bridge reported of it, awaiting_take while its settled line waited for its row's sync
// among them, also for a line marked row_seen whose owed mark the journal holds with no handover
// (oweSeen), except that the take of a client that takes no receipts clears it only once a sync
// covers its row (awaitRecoveredRow). This bridge reports again the holds still due
// (awaitSettled).
func (b *bridge) reportRecovered() {
	if b.cfg.Held == nil {
		return
	}
	for a, s := range b.attempts {
		if s.handover == nil && s.taken && s.marked {
			if target, ok := heldTarget(b.heldDelivery(a)); ok {
				b.reportHeld(target, HeldNone)
			}
		}
		if s.handover == nil || !s.earlier {
			continue
		}
		d := recoveredDelivery(a, s.handover)
		target, ok := heldTarget(d)
		if !ok {
			continue
		}
		switch {
		case s.taken && b.awaitRecoveredRow(a, d, target):
			continue
		case s.taken:
			target.reason = HeldNone
		case s.outcome == recoveredTaken || s.outcome == recoveredReplayed:
			target.reason = HeldRecordUnsaved
		case s.outcome == recoveredUndecided || s.outcome == recoveredOwed:
			target.reason = HeldUndecidedInput
		default:
			continue
		}
		b.reportHeld(target, target.reason)
		if target.reason == HeldNone {
			continue
		}
		if b.heldSends == nil {
			b.heldSends = make(map[JournalAttempt]heldLine)
		}
		b.heldSends[a] = target
	}
	b.heldReported = false
	b.reportSession()
}
