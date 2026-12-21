package claudebridge

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// The bridge reports held Sends through heldreport.go. It clears an attempt only after durable
// positive take evidence, or where another attempt of its message supersedes its line, which is
// never written (supersede); other final answers retire the local count and leave Dispatch to clear
// the attempt in its settlement transaction. An undecided answer keeps both holds, and so does a
// non-take of a frame the bridge hands over once more (answerNotTaken), whose later take clears
// the hold reported before it. Config.Held nil reports nothing.

// heldLine keeps a held frame's reason and optional Dispatch report target. untaken marks a
// behind_undecided hold that the wait behind a frame with no take answer made (holdBehindUntaken),
// which that rule ends (endUntakenHolds); announced marks an undecided_input hold that a client's
// announcement of an undecided frame made (holdAnnounced), which the announcement's end ends
// (unannounce).
type heldLine struct {
	attempt   HeldAttempt
	byAttempt bool
	message   string
	reason    HeldReason
	untaken   bool
	announced bool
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
	b.holdAs(d, reason, false)
}

// holdAs is hold, with untaken the heldLine mark the new hold carries; a hold of the same reason
// stands as it is.
func (b *bridge) holdAs(d delivery, reason HeldReason, untaken bool) {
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
	s.reason, s.untaken = reason, untaken
	b.heldSends[key] = s
	b.reportHeld(s, reason)
	b.reportSession()
}

// unhold ends d's hold, d's take being durable, and re-reports the frames that waited behind it
// (reportAwaitingTake, endUntakenHolds). A person's Send whose client takes no receipts keeps its
// hold until a sync covers its row (awaitRow). A Send whose take owes its client a settled line
// that waits for its row's sync (settledAwaitsSync) goes from its hold straight to awaiting_take,
// which that line ends (endAwaitingTake): a none written between the two would show the Send with
// no held line while its row is unsynced, to a reader that loads the attempt then, or for good
// where the second report fails. owed is whether d was answered already in a way that owes its
// client that line, before its owed mark is durable (answerTaken); answering is whether another
// delivery of d's attempt, decided with it, waits for the take answer answerSynced gives it.
func (b *bridge) unhold(d delivery, owed, answering bool) {
	if b.cfg.Held == nil {
		return
	}
	if s, ok := b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}]; ok && !b.awaitRow(d) {
		if b.settledAwaitsSync(d, owed, answering) {
			b.awaitTake(d)
			b.reportSession()
		} else {
			b.reportHeld(s, HeldNone)
			b.retireHeld(d)
		}
	}
	b.reportAwaitingTake()
	b.endUntakenHolds(true)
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
// count (sessionHolds). Its own take still clears it (unhold). A hold the wait behind a frame with
// no take answer made is that rule's to end (endUntakenHolds).
func (b *bridge) reportAwaitingTake() {
	if b.framesHold() {
		return
	}
	moved := false
	for key, s := range b.heldSends {
		if s.reason != HeldBehindUndecided || s.untaken {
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

// untakenReportAfter is how long a queued frame waits behind a frame with no take answer before
// the bridge reports it held behind_undecided (holdBehindUntaken), and how long an open of the
// journal tried again runs before the frames that wait on it get the answer of the journal's
// outage (openOutlasted): the held line shows within the 30 s from the start of the wait it
// explains (untakenDue) that the person is promised, with room for the report's way to Dispatch
// and the view.
const untakenReportAfter = 20 * time.Second

// untakenAhead is whether the queue waits on a frame Claude Code may never take: one the bridge is
// handing over (recording, handingOff, rehanding), one of the open step that Claude Code is not known
// to run (no started state or init of its step, and no model request since its hand-over), or one
// left undecided before its pass bound. framesHold covers such a frame only once its step has ended,
// and a Claude Code stopped while it holds the frame ends no step, so a Send behind it would show no
// held line until that frame's pass bound. A frame Claude Code runs is a running turn, behind which
// a Send waits awaiting its take, as long as the turn runs.
func (b *bridge) untakenAhead() bool {
	if b.recordingFrame != nil || b.handingOff != nil || b.rehanding != nil {
		return true
	}
	if len(b.taking) > 0 && !b.input.started && !b.input.seek {
		for _, d := range b.taking {
			if h := b.handed[d.uuid]; h == nil || !h.started {
				return true
			}
		}
	}
	for _, h := range b.handed {
		if h.undecided && !h.passed {
			return true
		}
	}
	return false
}

// trackUntaken keeps, at each input the loop takes, when the queue last began to wait on a frame
// Claude Code may never take (untakenSince, untakenAhead), and ends the hold holdBehindUntaken made
// of each frame that has gone to Claude Code (endUntakenHolds).
func (b *bridge) trackUntaken() {
	if b.cfg.Held == nil {
		return
	}
	switch ahead := b.untakenAhead(); {
	case !ahead:
		b.untakenSince = time.Time{}
	case b.untakenSince.IsZero():
		b.untakenSince = b.cfg.clock().Now()
	}
	b.endUntakenHolds(false)
}

// untakenDue is when q, a queued frame, is due its report behind a frame with no take answer:
// untakenReportAfter after the later of its own wait's start (queuedAt) and the moment the queue
// began to wait on such a frame (untakenSince). It is due none where it has no report target or is
// held already for anything but its take. The held line says that q waits behind an earlier
// message whose arrival is not yet known, and that wait starts only once such a message is ahead
// of it, at the frame ahead's hand-over: before then everything ahead of q was confirmed, and the
// line's words would be false. So the line lands within 30 s of the wait it explains, and a Send
// that waited behind running turns shows none while Claude Code takes its seconds to start the
// next frame, as it does for each frame it runs in turn.
func (b *bridge) untakenDue(q *delivery) (time.Time, bool) {
	if q.uuid == "" {
		return time.Time{}, false
	}
	if held, ok := b.heldSends[JournalAttempt{ID: q.id, UUID: q.uuid}]; ok && held.reason != HeldAwaitingTake {
		return time.Time{}, false
	}
	if q.queuedAt.IsZero() {
		q.queuedAt = b.cfg.clock().Now()
	}
	from := q.queuedAt
	if b.untakenSince.After(from) {
		from = b.untakenSince
	}
	return from.Add(untakenReportAfter), true
}

// untakenWait is the bridge's wait for the next queued or announced frame due its report behind a
// frame with no take answer (untakenDue), nil while the queue waits on no such frame or none is
// due.
func (b *bridge) untakenWait() <-chan time.Time {
	if b.cfg.Held == nil || b.claudeExited || b.untakenSince.IsZero() {
		b.untakenBound = nil
		return nil
	}
	var next time.Time
	for _, q := range b.waitingFrames() {
		if due, ok := b.untakenDue(q); ok && (next.IsZero() || due.Before(next)) {
			next = due
		}
	}
	if next.IsZero() {
		b.untakenBound = nil
		return nil
	}
	if b.untakenBound == nil || !next.Equal(b.untakenAt) {
		b.untakenAt = next
		b.untakenBound = b.cfg.clock().After(max(0, next.Sub(b.cfg.clock().Now())))
	}
	return b.untakenBound
}

// waitingFrames is each frame that waits to go to Claude Code: the bridge's queue, in its order,
// then each frame a client announces (announced) whose line has not come.
func (b *bridge) waitingFrames() []*delivery {
	frames := make([]*delivery, 0, len(b.queue)+len(b.announced))
	for i := range b.queue {
		frames = append(frames, &b.queue[i])
	}
	for _, a := range b.announced {
		if !a.line {
			frames = append(frames, &a.d)
		}
	}
	return frames
}

// holdBehindUntaken reports held behind_undecided, and so counts in the session's holds, each
// queued or announced frame due its report behind a frame with no take answer (untakenDue). The
// report decides nothing: the frame keeps its place and its line its answer. The hold of a queued
// frame lasts while it waits queued, or taken out by a Stop that has not answered, through each
// frame ahead of it that goes past at its pass bound, until it goes to Claude Code itself or a
// durable take leaves the queue waiting on no frame Claude Code may never take (endUntakenHolds);
// an announced frame's lasts until its announcement ends (unannounce).
func (b *bridge) holdBehindUntaken() {
	b.untakenBound = nil
	if b.untakenSince.IsZero() {
		return
	}
	now := b.cfg.clock().Now()
	for _, q := range b.waitingFrames() {
		if due, ok := b.untakenDue(q); ok && !due.After(now) {
			b.log.Printf("Envoy delivery %s has waited %v behind a frame Claude Code has not taken: it is reported held behind it", q.id, untakenReportAfter)
			b.holdAs(*q, HeldBehindUndecided, true)
		}
	}
}

// announcedFrame is a frame a client announces while it waits in the client's own queue
// (InboxWaitingVariable): one the client hands Claude Code by another way than an inbox line, or
// one queued behind such a frame whose line the client has not written yet. d names its attempt,
// under the id and row ids its line carries, and the start of its person's wait (queuedAt). line is
// that a line of it has come: the bridge holds that line, which governs the frame's hold from then
// on (lineCame). undecided is that the client announces the frame undecided (waitingUndecided).
type announcedFrame struct {
	d         delivery
	line      bool
	undecided bool
}

// announce takes a, a frame a client announces: its wait counts from the start its line names, or
// from now where that names none or a later time. A line of it the bridge holds already governs it
// (announcedFrame.line). One announced undecided is held at once (holdAnnounced).
func (b *bridge) announce(a *announcedFrame) {
	if now := b.cfg.clock().Now(); a.d.queuedAt.IsZero() || a.d.queuedAt.After(now) {
		a.d.queuedAt = now
	}
	key := JournalAttempt{ID: a.d.id, UUID: a.d.uuid}
	a.line = b.waitsQueued(key) || b.handed[a.d.uuid] != nil || slices.ContainsFunc(b.taking, func(d delivery) bool { return d.id == key.ID && d.uuid == key.UUID })
	b.announced = append(b.announced, a)
	if a.undecided && !a.line {
		b.log.Printf("Envoy delivery %s is announced undecided in its client's queue: its client cannot yet tell whether Claude Code has it", a.d.id)
		b.holdAnnounced(a.d)
		return
	}
	b.log.Printf("Envoy delivery %s is announced waiting in its client's queue", a.d.id)
}

// holdAnnounced reports d, a frame its client announces undecided, held undecided_input, which the
// session's count reads, where the bridge holds it for nothing yet: its client hands it over in no
// way while it cannot tell whether Claude Code has it, so nothing of the bridge's own would show
// the person a held line for it. A hold the bridge's own evidence made stays that evidence's.
func (b *bridge) holdAnnounced(d delivery) {
	if b.cfg.Held == nil {
		return
	}
	key := JournalAttempt{ID: d.id, UUID: d.uuid}
	if _, held := b.heldSends[key]; held {
		return
	}
	b.hold(d, HeldUndecidedInput)
	if s, ok := b.heldSends[key]; ok {
		s.announced = true
		b.heldSends[key] = s
	}
}

// lineCame marks each announcement of d's frame as one whose line has come (announcedFrame.line).
func (b *bridge) lineCame(d delivery) {
	for _, a := range b.announced {
		if a.d.id == d.id && a.d.uuid == d.uuid {
			a.line = true
		}
	}
}

// unannounce ends a's announcement, as its client started or withdrew the frame or closed the
// connection. Where no line of it has come, a hold the bridge reported of it ends, since only that
// client delivers the frame and the bridge holds nothing of it. Where its line has come, the hold
// is that line's, which the line's own state keeps or ends (endUntakenHolds): the client ends the
// announcement of a frame it writes as a line only once the bridge has answered that line. The
// hold an undecided announcement made (holdAnnounced) ends with it whatever has come: its client
// ends that announcement once it has decided the frame, as it accepts the Send or posts its
// cannot-tell reply, and the close can reach the bridge after the line the client then writes.
func (b *bridge) unannounce(a *announcedFrame) {
	b.announced = slices.DeleteFunc(b.announced, func(other *announcedFrame) bool { return other == a })
	if s := b.heldSends[JournalAttempt{ID: a.d.id, UUID: a.d.uuid}]; !a.line || a.undecided && s.announced {
		b.dropHold(a.d)
	}
	b.log.Printf("Envoy delivery %s is announced no more", a.d.id)
}

// endUntakenHolds ends each hold holdBehindUntaken made whose frame has gone to Claude Code or
// left the queue, and, at a durable take (taken, unhold) after which the queue waits on no frame
// Claude Code may never take (untakenAhead), every other one too: the frame is re-reported
// awaiting_take, which leaves the session's count and which only its own durable take ends
// (unhold), and from its handover the bridge's own evidence of it governs its hold. The hold does
// not end at the moment a frame ahead goes past at its pass bound and the next is not yet handed
// over: the frame still waits behind that next one. One still queued while a frame Claude Code
// may still hold keeps the queue (framesHold) stays behind_undecided as that rule's hold
// (reportAwaitingTake).
func (b *bridge) endUntakenHolds(taken bool) {
	every := taken && !b.untakenAhead()
	moved := false
	for key, s := range b.heldSends {
		if !s.untaken || s.reason != HeldBehindUndecided || b.isAnnounced(key) {
			continue
		}
		queued := b.waitsQueued(key)
		if queued && !every {
			continue
		}
		s.untaken = false
		if !queued || !b.framesHold() {
			s.reason = HeldAwaitingTake
			b.reportHeld(s, HeldAwaitingTake)
			moved = true
		}
		b.heldSends[key] = s
	}
	if moved {
		b.reportSession()
	}
}

// waitsQueued is whether the frame of a waits in the bridge's queue, or out of it in a withdrawal
// of a Stop that has not answered, which gives it back where that Stop did not take.
func (b *bridge) waitsQueued(a JournalAttempt) bool {
	is := func(d delivery) bool { return d.id == a.ID && d.uuid == a.UUID }
	if slices.ContainsFunc(b.queue, is) {
		return true
	}
	for _, w := range b.withdrawing {
		if slices.ContainsFunc(w.lines, func(l withheldLine) bool { return is(l.d) }) {
			return true
		}
	}
	return false
}

// isAnnounced is whether a is the attempt of a frame a client announces (announced) whose line has
// not come.
func (b *bridge) isAnnounced(a JournalAttempt) bool {
	return slices.ContainsFunc(b.announced, func(f *announcedFrame) bool { return !f.line && f.d.id == a.ID && f.d.uuid == a.UUID })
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
		bound = b.cfg.clock().After(programbound.Of(&heldCloseTimeoutBound))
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
