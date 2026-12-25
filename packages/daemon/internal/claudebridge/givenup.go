package claudebridge

const legacyRelayAttemptsBeforeFailed = 3

func givenUpAt(receipts bool) int {
	if receipts {
		return relayAttemptsBeforeFailed
	}
	return legacyRelayAttemptsBeforeFailed
}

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

func (b *bridge) givenUp(d delivery) bool {
	message, ok := legacySend(d)
	if !ok {
		return false
	}
	s := b.attempts[JournalAttempt{ID: message, UUID: heldTag(message)}]
	return s != nil && s.refused >= legacyRelayAttemptsBeforeFailed
}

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

func (b *bridge) replyGivenUps(records []JournalRecord) {
	for _, r := range records {
		if r.Kind == JournalRefused && r.Count == legacyRelayAttemptsBeforeFailed && r.DispatchMessageID != "" && r.ID == r.DispatchMessageID {
			b.replyGivenUp(r.DispatchMessageID, r.Drop)
		}
	}
}
