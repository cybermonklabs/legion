package claudebridge

// A person's Send of claude-envoy 7.3.0 to 10.0.6 has no receipts and posts nothing to Dispatch
// when its relay gives a frame up, so the bridge counts the Send's lasting drops and gives it up
// itself. The Send's own line and that client's cards of it are one frame (heldAttempt). After
// each lasting drop before the give-up, the bridge hands the line over once more itself, and a
// line whose client still waits for its answer gets that answer only once the new offer is
// decided (goesAgain). The client sends a Send it was answered not taken again only as a card, and
// its relay gives the frame up at its third failed delivery, line and cards together. A stop's
// cancel answered cancelled counts toward no give-up: it follows a person's Stop, and puts the
// frame back in the queue (giveBack), never through decideNotTaken.

// legacyRelayAttemptsBeforeFailed is the failed delivery at which the relay of claude-envoy 7.3.0
// to 10.0.6 gives a frame up, its RELAY_ATTEMPTS_BEFORE_FAILED. Those releases are frozen, so this
// count stays what they shipped whatever packages/contracts says now (relayAttemptsBeforeFailed,
// the current plugin's count).
const legacyRelayAttemptsBeforeFailed = 3

// givenUpAt is the refusal of a frame at which its client gives the frame up, by its line's
// take_receipts mark: a marked line is the current claude-envoy's (relayAttemptsBeforeFailed), and
// an unmarked one is of claude-envoy 7.3.0 to 10.0.6 (legacyRelayAttemptsBeforeFailed).
func givenUpAt(receipts bool) int {
	if receipts {
		return relayAttemptsBeforeFailed
	}
	return legacyRelayAttemptsBeforeFailed
}

// countDrop counts drop, a lasting drop of the frame of found that evidence decided Claude Code
// did not take, once toward the give-up of the Send of claude-envoy 7.3.0 to 10.0.6 that frame
// stands for (legacySend). The count lives on the Send's own attempt, its message's line, and a
// card's own attempt keeps it too, so a restart that holds either reads the Send given up
// (answeredFromJournal, cardGivenUp, recoverAttempt). Each count is journaled with its drop and
// the Send's message. At the third the Send is given up: nothing of it goes to Claude Code again,
// and once that count is durable the bridge posts the drop's error reply to Dispatch
// (replyGivenUp). A Send whose frame went past its pass bound undecided (untold) goes again no
// more (goesAgain), so its first drop after that bound gives it up the same way, counted as the
// third, so a restart reads it given up too.
func (b *bridge) countDrop(found []delivery, drop string) {
	for _, d := range found {
		message, ok := legacySend(d)
		if !ok {
			continue
		}
		own := JournalAttempt{ID: message, UUID: heldTag(message)}
		s := b.stateOf(own)
		s.refused++
		if _, untold := b.untold[d.uuid]; untold && s.refused < legacyRelayAttemptsBeforeFailed {
			s.refused = legacyRelayAttemptsBeforeFailed
		}
		records := []JournalRecord{{Kind: JournalRefused, ID: own.ID, UUID: own.UUID, DispatchMessageID: message, Count: s.refused, Drop: drop}}
		if a := (JournalAttempt{ID: d.id, UUID: d.uuid}); a != own {
			b.stateOf(a).refused = s.refused
			records = append(records, JournalRecord{Kind: JournalRefused, ID: a.ID, UUID: a.UUID, DispatchMessageID: message, Count: s.refused, Drop: drop})
		}
		op := &journalOp{records: records, durable: func() {}, unwritable: keepTrying}
		if s.refused == legacyRelayAttemptsBeforeFailed {
			b.log.Printf("Envoy delivery %s, a frame of Dispatch message %s, is not taken a third time, or once past its pass bound: that Send is given up", d.id, message)
			op.durable = func() { b.replyGivenUp(message, drop) }
		}
		b.record(op)
		return
	}
}

// givenUp is whether the Send of claude-envoy 7.3.0 to 10.0.6 that d is a frame of is given up
// (countDrop).
func (b *bridge) givenUp(d delivery) bool {
	message, ok := legacySend(d)
	if !ok {
		return false
	}
	s := b.attempts[JournalAttempt{ID: message, UUID: heldTag(message)}]
	return s != nil && s.refused >= legacyRelayAttemptsBeforeFailed
}

// replyGivenUp posts to Dispatch the error reply of message, a Send given up at drop, its third
// lasting drop (HeldReporter.GivenUpReply), apart from the loop, and tries a read or a post that
// fails again on the clock (readBackoff). A drop with no reply, or a pane with no Dispatch, posts
// nothing. Nor does a Send whose cannot-tell reply the bridge posts (replyCannotTell): the
// given-up text says Claude Code did not run it, which the bridge cannot tell, and Dispatch lets an
// error reply replace the cannot-tell reply.
func (b *bridge) replyGivenUp(message, drop string) {
	_, untold := b.cannotTellReplies[message]
	if _, replying := b.givingUp[message]; replying || untold || b.cfg.Held == nil || givenUpReplies[drop] == "" {
		return
	}
	if b.givingUp == nil {
		b.givingUp = make(map[string]int)
	}
	b.givingUp[message] = 0
	b.startGivenUpReply(message, drop)
}

// startGivenUpReply makes the reply of message's give-up at drop apart from the loop, which takes
// its end from replied.
func (b *bridge) startGivenUpReply(message, drop string) {
	replying, ends, stop := b.cfg.Held.GivenUpReply(message, drop), b.replied, b.stop
	go func() {
		select {
		case replied := <-replying:
			send(ends, stop, replyEnd{message: message, replied: replied, drop: drop})
		case <-stop:
		}
	}()
}

// givenUpReplyEnded takes the end of a reply of a give-up, or of the wait before it is made again.
func (b *bridge) givenUpReplyEnded(end replyEnd) {
	failed, replying := b.givingUp[end.message]
	switch {
	case !replying:
	case end.retry:
		b.startGivenUpReply(end.message, end.drop)
	case end.replied.Err != nil:
		failed++
		b.givingUp[end.message] = failed
		wait := readBackoff(failed)
		b.log.Printf("could not post the give-up of Dispatch message %s to Dispatch: %v; it is tried again in %v", end.message, end.replied.Err, wait)
		sendAfter(b.cfg.clock(), b.stop, wait, b.replied, replyEnd{message: end.message, drop: end.drop, retry: true})
	case end.replied.Attempt > 0:
		delete(b.givingUp, end.message)
		b.log.Printf("posted to Dispatch that the bridge gave up attempt %d of Dispatch message %s", end.replied.Attempt, end.message)
	default:
		delete(b.givingUp, end.message)
		b.log.Printf("Dispatch's record of Dispatch message %s shows no one attempt of this session that nothing settled: no give-up is posted", end.message)
	}
}

// replyGivenUps has Dispatch, for each Send of claude-envoy 7.3.0 to 10.0.6 the opened journal
// holds given up, hear of the give-up where it has not: a bridge that died once the third count
// was durable, before its reply reached Dispatch, left the Send there accepted with no word. The
// reply goes only where Dispatch shows the attempt accepted and unsettled, so a reply that reached
// it is not posted twice.
func (b *bridge) replyGivenUps(records []JournalRecord) {
	for _, r := range records {
		if r.Kind == JournalRefused && r.Count == legacyRelayAttemptsBeforeFailed && r.DispatchMessageID != "" && r.ID == r.DispatchMessageID {
			b.replyGivenUp(r.DispatchMessageID, r.Drop)
		}
	}
}
