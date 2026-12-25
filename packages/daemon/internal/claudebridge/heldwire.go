package claudebridge

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

type heldLine struct {
	attempt   HeldAttempt
	byAttempt bool
	message   string
	reason    HeldReason
	untaken   bool
	announced bool
}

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

func (b *bridge) hold(d delivery, reason HeldReason) {
	b.holdAs(d, reason, false)
}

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

func unmarkedSend(d delivery) bool {
	return d.message != "" && !d.receipts
}

func (b *bridge) holdUnmarked(d delivery) {
	if !unmarkedSend(d) {
		return
	}
	if _, held := b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}]; !held {
		b.hold(d, HeldAwaitingTake)
	}
}

func (b *bridge) holdUnmarkedQueue() {
	if b.cfg.Held == nil || b.native == nil || b.framesHold() {
		return
	}
	for _, d := range b.queue {
		b.holdUnmarked(d)
	}
}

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

type rowWait struct {
	d    delivery
	from uint64
}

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

func (b *bridge) endRowWaits() {
	b.rowWaits = slices.DeleteFunc(b.rowWaits, func(w rowWait) bool {
		synced, _, lost := b.rows.rowSync(b.rowOf(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}))
		if synced {
			b.dropHold(w.d)
		}
		return synced || lost
	})
}

func (b *bridge) missedRows(read uint64) {
	b.rowWaits = slices.DeleteFunc(b.rowWaits, func(w rowWait) bool {
		synced, found, lost := b.rows.rowSync(b.rowOf(JournalAttempt{ID: w.d.id, UUID: w.d.uuid}))
		return w.from != 0 && read >= w.from && !synced && !found && !lost
	})
}

func (b *bridge) dropHold(d delivery) {
	if s, ok := b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}]; ok {
		b.reportHeld(s, HeldNone)
		b.retireHeld(d)
	}
}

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

const untakenReportAfter = 20 * time.Second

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

type announcedFrame struct {
	d         delivery
	line      bool
	undecided bool
}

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

func (b *bridge) lineCame(d delivery) {
	for _, a := range b.announced {
		if a.d.id == d.id && a.d.uuid == d.uuid {
			a.line = true
		}
	}
}

func (b *bridge) unannounce(a *announcedFrame) {
	b.announced = slices.DeleteFunc(b.announced, func(other *announcedFrame) bool { return other == a })
	if s := b.heldSends[JournalAttempt{ID: a.d.id, UUID: a.d.uuid}]; !a.line || a.undecided && s.announced {
		b.dropHold(a.d)
	}
	b.log.Printf("Envoy delivery %s is announced no more", a.d.id)
}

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

func (b *bridge) isAnnounced(a JournalAttempt) bool {
	return slices.ContainsFunc(b.announced, func(f *announcedFrame) bool { return !f.line && f.d.id == a.ID && f.d.uuid == a.UUID })
}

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

func (b *bridge) retireUnread(d delivery) {
	if b.heldSends[JournalAttempt{ID: d.id, UUID: d.uuid}].reason == HeldUndecidedInput {
		return
	}
	b.retireHeld(d)
}

func (b *bridge) holdBehind() {
	if !b.framesHold() {
		return
	}
	for i := range b.queue {
		b.saveBehind(&b.queue[i])
		b.hold(b.queue[i], HeldBehindUndecided)
	}
}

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

func (b *bridge) endHeld() {
	if b.cfg.Held == nil || b.heldEnded {
		return
	}
	b.heldEnded = true
	b.cfg.Held.Session(0, HeldNone)
}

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
