package main

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
)

type relayPhase uint8

const (
	relayPhaseUnsent relayPhase = iota
	relayPhaseSent
	relayPhaseSettled
	relayPhaseAcknowledged
	relayPhaseCompleted
	relayPhaseFinished
)

func (p relayPhase) settled() bool { return p >= relayPhaseSettled }

func (p relayPhase) acknowledged() bool {
	return p == relayPhaseAcknowledged || p == relayPhaseFinished
}

func (p relayPhase) completed() bool { return p >= relayPhaseCompleted }

type relayReceiptMark uint8

const (
	relayReceiptNone relayReceiptMark = iota
	relayReceiptOpen
	relayReceiptClosed
)

type relayRoleState uint8

const (
	relayRoleNone relayRoleState = iota
	relayRoleOwed
	relayRoleInFlight
	relayRoleSent
)

func (m *sessionRelays) receiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.receipt != relayReceiptNone || identity.phase.completed() {
		return
	}
	m.outcomes().received(identity.key.seq <= record.positions[identity.key.streamID].boundary)
	if identity.phase == relayPhaseAcknowledged {
		identity.receipt = relayReceiptClosed
		return
	}
	identity.receipt = relayReceiptOpen
	record.open++
	m.openReceipts++
}

func (m *sessionRelays) closeReceiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.receipt == relayReceiptOpen {
		identity.receipt = relayReceiptClosed
		record.open--
		m.openReceipts--
	}
}

func (m *sessionRelays) countingLocked(record *relayRecord, identity *relayIdentity) bool {
	return identity != nil && !identity.phase.completed() && m.heldLocked(record, identity)
}

func (m *sessionRelays) proveLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	if !token.is(relayTokenPublished) {
		if !token.is(relayTokenUnsent) {
			token.state |= relayTokenProven
		}
		m.sentLocked(record, identity, token.again)
	}
	m.publishedLocked(token)
}

// replyCountedLocked routes an answer through token, live or through a forgotten token, to its
// event's transition: a progress, an edge relay socket's answer to a copy it withholds (edge;
// refused for one that counts a refusal under reason), or the session's received, done or nak.
func (m *sessionRelays) replyCountedLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, live, edge, refused bool, reason string) {
	if record == nil || record.ended {
		return
	}
	switch {
	case reply == bus.RelayReplyProgress:
		m.progressLocked(token, record, identity)
	case edge:
		m.edgeAnsweredLocked(token, record, identity, reply, live, refused, reason)
	case reply == bus.RelayReplyReceived:
		m.receivedLocked(token, record, identity)
	case reply == bus.RelayReplyDone && token.notice:
		m.noticeDoneLocked(token, record, identity)
	case reply == bus.RelayReplyDone:
		m.wholeDoneLocked(token, record, identity)
	case reply == bus.RelayReplyNak:
		m.sessionNakLocked(token, record, identity, live)
	}
}

// progressLocked is a progress: it proves its copy and moves nothing else.
func (m *sessionRelays) progressLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
}

// receivedLocked is the session's received: First, and for a whole copy the receipt.
func (m *sessionRelays) receivedLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	m.firstAnswerLocked(record, identity, token)
	if !token.notice && m.countingLocked(record, identity) {
		m.receiptLocked(record, identity)
	}
}

// wholeDoneLocked is the session's done to a whole copy: the completion, when the done is its
// entry's settling answer and the message is not completed.
func (m *sessionRelays) wholeDoneLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	if m.settlingAnswerLocked(token, record, identity) && m.countingLocked(record, identity) {
		m.completedLocked(record, identity)
	}
}

// noticeDoneLocked is the session's done to a notice: it clears the notice's pending mark, and
// settles the message with its too_large refusal when the done is its entry's settling answer and
// the message is not completed.
func (m *sessionRelays) noticeDoneLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	noticeAnsweredLocked(token, identity)
	if m.settlingAnswerLocked(token, record, identity) && m.countingLocked(record, identity) {
		m.noticeSettledLocked(record, identity)
	}
}

// settlingAnswerLocked gives a done's token its first answer if it has none and reports whether
// the done is its open entry's settling answer, which closes the entry.
func (m *sessionRelays) settlingAnswerLocked(token *relayToken, record *relayRecord, identity *relayIdentity) bool {
	if !token.is(relayTokenAnswered) {
		m.firstAnswerLocked(record, identity, token)
	}
	return closeEntryThrough(token, identity)
}

func closeEntryThrough(token *relayToken, identity *relayIdentity) bool {
	if identity == nil || identity.entry == 0 || token.entry != identity.entry {
		return false
	}
	identity.entry = 0
	return true
}

// sessionNakLocked is the session's nak: it counts the nak and closes the entry when its token is
// of the open entry.
func (m *sessionRelays) sessionNakLocked(token *relayToken, record *relayRecord, identity *relayIdentity, live bool) {
	m.proveLocked(token, record, identity)
	noticeAnsweredLocked(token, identity)
	m.nakLocked(identity, token, live)
	closeEntryThrough(token, identity)
}

// edgeAnsweredLocked is an edge relay socket's answer to a copy it withholds, which is no first
// answer and moves no entry: a withheld done or nak to a whole copy, or a withheld received to
// either copy, counts the refusal and the done settles the message; a done to a notice settles it
// under its too_large refusal; a nak to a notice, or with the bare mark, is a session's nak.
func (m *sessionRelays) edgeAnsweredLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, live, refused bool, reason string) {
	m.proveLocked(token, record, identity)
	if reply == bus.RelayReplyNak || reply == bus.RelayReplyDone {
		noticeAnsweredLocked(token, identity)
	}
	switch {
	case refused && (!token.notice || reply == bus.RelayReplyReceived):
		switch {
		case !m.countingLocked(record, identity):
		case reply == bus.RelayReplyDone:
			m.edgeSettledLocked(record, identity, reason)
		default:
			m.refusedLocked(identity, reason)
		}
	case reply == bus.RelayReplyNak:
		m.nakLocked(identity, token, live)
	case reply == bus.RelayReplyDone && m.countingLocked(record, identity):
		m.noticeSettledLocked(record, identity)
	}
}

func noticeAnsweredLocked(token *relayToken, identity *relayIdentity) {
	if token.notice && identity != nil {
		identity.notices = slices.DeleteFunc(identity.notices, func(pending string) bool { return pending == token.name })
	}
}

func (m *sessionRelays) firstAnswerLocked(record *relayRecord, identity *relayIdentity, token *relayToken) {
	token.state |= relayTokenAnswered
	if identity == nil {
		return
	}
	if identity.entry == 0 {
		identity.entries++
		identity.entry = identity.entries
		if identity.phase == relayPhaseSettled && m.heldLocked(record, identity) {
			identity.phase = relayPhaseSent
		}
	}
	token.entry = identity.entry
}

func (m *sessionRelays) nakLocked(identity *relayIdentity, token *relayToken, live bool) {
	if !live {
		if token.is(relayTokenSettled) {
			return
		}
		token.state |= relayTokenSettled
	}
	m.outcomes().count(outcomeNak)
	if identity != nil && !identity.phase.acknowledged() {
		identity.nakPending = true
	}
}

func (m *sessionRelays) settledWithoutCompletionLocked(record *relayRecord, identity *relayIdentity) {
	m.closeReceiptLocked(record, identity)
	if !identity.phase.settled() {
		identity.phase = relayPhaseSettled
	}
	m.settleLocked(record, identity)
}

func (m *sessionRelays) noticeSettledLocked(record *relayRecord, identity *relayIdentity) {
	identity.notices = nil
	m.refusedLocked(identity, refusalTooLarge)
	m.settledWithoutCompletionLocked(record, identity)
}

func (m *sessionRelays) edgeSettledLocked(record *relayRecord, identity *relayIdentity, reason string) {
	m.refusedLocked(identity, reason)
	m.settledWithoutCompletionLocked(record, identity)
}

func (m *sessionRelays) completedLocked(record *relayRecord, identity *relayIdentity) {
	m.receiptLocked(record, identity)
	m.outcomes().count(outcomeDone)
	acknowledged := identity.phase.acknowledged()
	identity.phase = relayPhaseCompleted
	if acknowledged {
		identity.phase = relayPhaseFinished
	}
	m.closeReceiptLocked(record, identity)
	m.settleLocked(record, identity)
	if identity.roleReceipt != nil {
		identity.role = relayRoleOwed
	}
	if acknowledged {
		m.receiptAfterAckLocked(record, identity)
	}
	m.dropFinishedLocked(record, identity)
}

func finishedIdentity(identity *relayIdentity) bool {
	return identity.phase == relayPhaseFinished && (identity.role == relayRoleNone || identity.role == relayRoleSent)
}

func (m *sessionRelays) dropFinishedLocked(record *relayRecord, identity *relayIdentity) {
	if finishedIdentity(identity) && m.heldLocked(record, identity) {
		m.dropIdentityLocked(record, identity)
	}
}

// acknowledgedLocked is the one transition of an acknowledgement the relay sent for a message
// the record holds, in a frame's answer, outside it, or for a copy the relay withholds itself.
func (m *sessionRelays) acknowledgedLocked(record *relayRecord, identity *relayIdentity) {
	if record == nil || record.ended || !m.heldLocked(record, identity) {
		return
	}
	m.closeReceiptLocked(record, identity)
	switch identity.phase {
	case relayPhaseUnsent, relayPhaseSent, relayPhaseSettled:
		identity.phase = relayPhaseAcknowledged
	case relayPhaseCompleted:
		identity.phase = relayPhaseFinished
	}
	m.settleLocked(record, identity)
	identity.nakPending = false
	m.receiptAfterAckLocked(record, identity)
	m.dropFinishedLocked(record, identity)
}

func (m *sessionRelays) acknowledgedOf(run *relayRun, streamID string, seq uint64) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if record := run.relay; record != nil {
		m.acknowledgedLocked(record, record.identities[relayIdentityKey{streamID: streamID, seq: seq}])
	}
}

// receiverSeenLocked closes the open client entries of a session whose delivery receiver changed:
// a new client instance holds none of the old one's entries, so their answers never come, and an
// answer through one of their tokens is a new client entry's first answer.
func (m *sessionRelays) receiverSeenLocked(record *relayRecord, receiver string) {
	if record == nil || record.ended || receiver == "" {
		return
	}
	if record.receiver != "" && record.receiver != receiver {
		for _, identity := range record.identities {
			if identity.entry != 0 {
				m.entryClosedLocked(record, identity)
			}
		}
	}
	record.receiver = receiver
}

func (m *sessionRelays) entryClosedLocked(record *relayRecord, identity *relayIdentity) {
	closed := identity.entry
	identity.entry = 0
	reopen := func(token *relayToken) {
		if token != nil && token.entry == closed {
			token.state &^= relayTokenAnswered
			token.entry = 0
		}
	}
	for _, kept := range identity.forgotten {
		reopen(kept)
	}
	for _, frame := range m.frames {
		if frame.relay == record && frame.identity == identity {
			reopen(frame.whole)
			reopen(frame.notice)
		}
	}
}

func (m *sessionRelays) receiptClaimLocked(record *relayRecord, identity *relayIdentity) *relayRoleReceipt {
	if record == nil || record.ended || !m.heldLocked(record, identity) || !identity.phase.completed() || identity.role != relayRoleOwed {
		return nil
	}
	identity.role = relayRoleInFlight
	return identity.roleReceipt
}

func (m *sessionRelays) receiptAfterAckLocked(record *relayRecord, identity *relayIdentity) {
	owed := m.receiptClaimLocked(record, identity)
	if owed == nil {
		return
	}
	m.lines.Add()
	go func() {
		defer m.lines.Done()
		m.settleOwedReceipt(context.Background(), record.sessionID, record, identity, owed, nil)
	}()
}

func (m *sessionRelays) dropAfterReceiptCheckLocked(record *relayRecord, identity *relayIdentity) {
	m.receiptAfterAckLocked(record, identity)
	m.dropIdentityLocked(record, identity)
}

type relayRemoval uint8

const (
	relayRemovalNotFound relayRemoval = iota
	relayRemovalBelowFirst
)

// removedLocked applies the stream's removal of a message (how) and reports whether it counts a
// stream_removed expiry, which only an owed message the relay has not acknowledged does. A message
// the relay acknowledged left the stream by that acknowledgement, so while it is owed it stays in
// the record, and in the owed readings, until the record drops it.
func (m *sessionRelays) removedLocked(record *relayRecord, identity *relayIdentity, how relayRemoval, owed bool) bool {
	switch {
	case identity.phase == relayPhaseUnsent:
		m.settleLocked(record, identity)
		m.dropAfterReceiptCheckLocked(record, identity)
	case owed && !identity.phase.acknowledged():
		m.settleLocked(record, identity)
		m.dropAfterReceiptCheckLocked(record, identity)
		return true
	case how == relayRemovalBelowFirst && !owed:
		m.dropAfterReceiptCheckLocked(record, identity)
	}
	return false
}

// receiptInFrameLocked claims the role receipt that a live frame's answer publishes before its
// acknowledgement. A frame whose message the record does not hold owes one only when its done
// answered its whole copy, which the edge did not withhold, and its message did not fold into the
// done ranges.
func (m *sessionRelays) receiptInFrameLocked(frame *relayFrame) *relayRoleReceipt {
	if frame.identity == nil {
		if frame.receipt != nil && frame.wholeDone && !frame.folded {
			return frame.receipt
		}
		return nil
	}
	return m.receiptClaimLocked(frame.relay, frame.identity)
}

// receiptResultLocked applies a role receipt's publish result to its message as the message
// stands at the result, and returns the result to count (roleReceiptAgain, which counts nothing,
// for a failure the frame's next copy retries) and the answer frame, the claiming frame or nil,
// gives the consumer.
func (m *sessionRelays) receiptResultLocked(record *relayRecord, identity *relayIdentity, frame *relayFrame, result roleReceiptResult) (roleReceiptResult, string) {
	retry := result == roleReceiptNotStored && frame != nil && frame.delivered < relayReceiptDeliveries
	switch {
	case record == nil || record.ended || !m.heldLocked(record, identity):
		switch {
		case frame == nil:
			return result, ""
		case retry:
			return roleReceiptAgain, bus.RelayReplyNak
		}
		return result, bus.RelayReplyDone
	case identity.phase == relayPhaseCompleted && frame != nil:
		if retry {
			identity.role = relayRoleOwed
			return roleReceiptAgain, bus.RelayReplyNak
		}
		identity.role = relayRoleSent
		return result, bus.RelayReplyDone
	}
	identity.role = relayRoleSent
	m.dropFinishedLocked(record, identity)
	return result, ""
}

func (m *sessionRelays) refusedLocked(identity *relayIdentity, reason string) {
	if identity.refused {
		return
	}
	identity.refused = true
	m.outcomes().refused(reason)
}

func (m *sessionRelays) refuse(run *relayRun, streamID string, msg bus.SessionMessage, reason string, acked bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record, identity := m.messageIdentityLocked(run, streamID, msg)
	if identity == nil {
		return
	}
	if !identity.phase.settled() {
		m.refusedLocked(identity, reason)
	}
	if acked {
		m.acknowledgedLocked(record, identity)
	}
}
