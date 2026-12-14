package claudebridge

// The bridge reports held Sends through heldreport.go. It clears an attempt only after durable
// positive take evidence; other final answers retire the local count and leave Dispatch to clear
// the attempt in its settlement transaction. An undecided answer keeps both holds.
// Config.Held nil reports nothing.

// heldLine is a person's Send the bridge reports held: the line it reports for, the attempt
// it names or its message alone (heldAttemptOf), and why.
type heldLine struct {
	attempt   HeldAttempt
	byAttempt bool
	message   string
	reason    HeldReason
}

// heldTarget is how d is reported: by its Dispatch attempt where its line names one, else by its
// message; a line with no message is no person's Send and is not reported.
func heldTarget(d delivery) (heldLine, bool) {
	if d.message == "" || d.uuid == "" {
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
	b.cfg.Held.Message(s.message, reason)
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

// unhold ends d's hold, d's take being durable.
func (b *bridge) unhold(d delivery) {
	if b.cfg.Held == nil {
		return
	}
	key := JournalAttempt{ID: d.id, UUID: d.uuid}
	s, ok := b.heldSends[key]
	if !ok {
		return
	}
	b.reportHeld(s, HeldNone)
	b.retireHeld(d)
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

// holdBehind holds each person's Send in the queue while a frame Claude Code may still hold keeps
// it from being written (framesHold).
func (b *bridge) holdBehind() {
	if b.cfg.Held == nil || !b.framesHold() {
		return
	}
	for _, d := range b.queue {
		b.hold(d, HeldBehindUndecided)
	}
}

// reportSession reports the session's held count where it changed: with record_unsaved where
// any Send's take waits for the journal, the graver reason, else behind_undecided.
func (b *bridge) reportSession() {
	count, reason := len(b.heldSends), HeldNone
	for _, s := range b.heldSends {
		if s.reason == HeldRecordUnsaved || reason == HeldNone {
			reason = s.reason
		}
	}
	if b.heldReported && count == b.heldCount && reason == b.heldReason {
		return
	}
	b.heldReported, b.heldCount, b.heldReason = true, count, reason
	b.cfg.Held.Session(count, reason)
}

// endHeld retires this process's active count at exit. Unresolved attempt holds remain in
// Dispatch for settlement or positive take evidence from a later bridge.
func (b *bridge) endHeld() {
	if b.cfg.Held == nil {
		return
	}
	b.heldSends = nil
	b.heldReported = false
	b.reportSession()
	b.cfg.Held.Close()
}

// reportRecovered sends, once a restart has decided, the held state of each person's Send an
// earlier bridge handed over, since that bridge may have reported it held for either reason, and
// then the session's count:
//
//   - a take the journal holds: cleared;
//   - taken by the restart (C2) or handed over once more (C1): record_unsaved, until the decided
//     record or the replay's take is durable (unhold);
//   - left undecided (C3, or no C1 witness) or owed (C4): behind_undecided, the undecided input
//     being its own frame.
func (b *bridge) reportRecovered() {
	if b.cfg.Held == nil {
		return
	}
	for a, s := range b.attempts {
		if s.handover == nil || !s.earlier {
			continue
		}
		target, ok := heldTarget(delivery{id: a.ID, uuid: a.UUID, legacy: s.handover.LegacyUUID, message: s.handover.Message})
		if !ok {
			continue
		}
		switch {
		case s.taken:
			target.reason = HeldNone
		case s.outcome == recoveredTaken || s.outcome == recoveredReplayed:
			target.reason = HeldRecordUnsaved
		case s.outcome == recoveredUndecided || s.outcome == recoveredOwed:
			target.reason = HeldBehindUndecided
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
