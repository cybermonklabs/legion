package claudebridge

import "time"

// A normal short group commit produces no hold report. A longer pending sync announces the hold
// after 15 seconds, leaving another report-timeout interval inside the agreed 30-second bound.
const outputHeldDelay = 15 * time.Second

type sessionHeldIdentity struct {
	message string
	uuid    string
	id      string
}

func heldIdentity(a JournalAttempt, message string) sessionHeldIdentity {
	if message != "" {
		return sessionHeldIdentity{message: message}
	}
	if a.UUID != "" {
		return sessionHeldIdentity{uuid: a.UUID}
	}
	return sessionHeldIdentity{id: a.ID}
}

// trackOutput reports only display metadata. It neither changes the journal operation's result
// nor releases a line, and it clears no attempt hold when the operation becomes durable.
func (b *bridge) trackOutput(op *journalOp, naming []JournalAttempt) {
	if b.cfg.Held == nil || len(naming) == 0 {
		return
	}
	if b.outputBlocks == nil {
		b.outputBlocks = make(map[JournalAttempt]int)
	}
	for _, a := range naming {
		b.outputBlocks[a]++
	}
	durable := op.durable
	op.durable = func() {
		durable()
		for _, a := range naming {
			b.outputBlocks[a]--
			if b.outputBlocks[a] == 0 {
				delete(b.outputBlocks, a)
			}
		}
		b.refreshOutputHold()
	}
	if b.outputHoldVisible {
		b.reportSession()
	} else if b.outputHoldBound == nil {
		b.outputHoldBound = b.cfg.clock().After(outputHeldDelay)
	}
}

func (b *bridge) hasOutputHold() bool {
	for _, f := range b.unsealed {
		if b.outputBlocks[f.attempt] > 0 {
			return true
		}
	}
	return false
}

func (b *bridge) showOutputHold() {
	b.outputHoldBound = nil
	if b.cfg.Held != nil && b.hasOutputHold() {
		b.outputHoldVisible = true
		b.reportSession()
	}
}

func (b *bridge) refreshOutputHold() {
	if !b.hasOutputHold() {
		b.outputHoldBound = nil
		if b.outputHoldVisible {
			b.outputHoldVisible = false
			b.reportSession()
		}
	} else if b.outputHoldVisible {
		b.reportSession()
	}
}

// sessionHolds is the distinct union of delivery holds and visibly blocked unsealed output.
// A message present in both contributes once; agent frames without a message use their UUID.
func (b *bridge) sessionHolds() (int, HeldReason) {
	identities := make(map[sessionHeldIdentity]struct{}, len(b.heldSends))
	if len(b.heldSends) == 0 && !b.outputHoldVisible {
		return 0, HeldNone
	}
	reason := HeldNone
	for a, held := range b.heldSends {
		message := held.message
		if held.byAttempt {
			message = held.attempt.MessageID
		}
		identities[heldIdentity(a, message)] = struct{}{}
		if held.reason == HeldRecordUnsaved || reason == HeldNone {
			reason = held.reason
		}
	}
	if b.outputHoldVisible {
		for _, f := range b.unsealed {
			if b.outputBlocks[f.attempt] > 0 {
				identities[heldIdentity(f.attempt, f.message)] = struct{}{}
				reason = HeldOutputUnsaved
			}
		}
	}
	return len(identities), reason
}
