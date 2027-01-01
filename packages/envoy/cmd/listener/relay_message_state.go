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

func (m *sessionRelays) receiptLocked(record *relayRecord, identity *relayIdentity, answered countedDelivery) {
	if identity.receipt != relayReceiptNone || identity.phase.completed() {
		return
	}
	m.outcomes().received(answered, identity.key.seq <= record.positions[identity.key.streamID].boundary)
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
		m.sentLocked(token, record, identity)
	}
	m.publishedLocked(token)
}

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

func (m *sessionRelays) progressLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
}

func (m *sessionRelays) receivedLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	m.firstAnswerLocked(record, identity, token)
	if !token.notice && m.countingLocked(record, identity) {
		m.receiptLocked(record, identity, token.copied)
	}
}

func (m *sessionRelays) wholeDoneLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	if m.settlingAnswerLocked(token, record, identity) && m.countingLocked(record, identity) {
		m.completedLocked(record, identity, token.copied)
	}
}

func (m *sessionRelays) noticeDoneLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	noticeAnsweredLocked(token, identity)
	if m.settlingAnswerLocked(token, record, identity) && m.countingLocked(record, identity) {
		m.noticeSettledLocked(record, identity, token.copied)
	}
}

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

func (m *sessionRelays) sessionNakLocked(token *relayToken, record *relayRecord, identity *relayIdentity, live bool) {
	m.proveLocked(token, record, identity)
	noticeAnsweredLocked(token, identity)
	m.nakLocked(identity, token, live)
	closeEntryThrough(token, identity)
}

func edgeRefuses(token *relayToken, reply string, refused bool) bool {
	return refused && (!token.notice || reply == bus.RelayReplyReceived)
}

func (m *sessionRelays) edgeRefusedLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, refused bool, reason string) {
	if edgeRefuses(token, reply, refused) && m.countingLocked(record, identity) {
		m.refusedLocked(identity, token.copied, reason)
	}
}

func (m *sessionRelays) edgeAnsweredLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, live, refused bool, reason string) {
	m.proveLocked(token, record, identity)
	if reply == bus.RelayReplyNak || reply == bus.RelayReplyDone {
		noticeAnsweredLocked(token, identity)
	}
	switch {
	case edgeRefuses(token, reply, refused):
		switch {
		case !m.countingLocked(record, identity):
		case reply == bus.RelayReplyDone:
			m.edgeSettledLocked(record, identity, token.copied, reason)
		default:
			m.refusedLocked(identity, token.copied, reason)
		}
	case reply == bus.RelayReplyNak && refused:
		m.nakLocked(identity, token, live)
	case reply == bus.RelayReplyDone && m.countingLocked(record, identity):
		m.noticeSettledLocked(record, identity, token.copied)
	}
}

func noticeAnsweredLocked(token *relayToken, identity *relayIdentity) {
	if token.notice && identity != nil {
		identity.notices = slices.DeleteFunc(identity.notices, func(pending *relayToken) bool { return pending == token })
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
	m.outcomes().nak(token.copied)
	if identity != nil && !identity.phase.acknowledged() {
		identity.nakPending = true
	}
}

func (m *sessionRelays) settledWithoutCompletionLocked(record *relayRecord, identity *relayIdentity) {
	if !identity.phase.settled() {
		identity.phase = relayPhaseSettled
	}
	m.settleLocked(record, identity)
}

func (m *sessionRelays) noticeSettledLocked(record *relayRecord, identity *relayIdentity, answered countedDelivery) {
	identity.notices = nil
	m.refusedLocked(identity, answered, refusalTooLarge)
	m.settledWithoutCompletionLocked(record, identity)
}

func (m *sessionRelays) edgeSettledLocked(record *relayRecord, identity *relayIdentity, answered countedDelivery, reason string) {
	m.refusedLocked(identity, answered, reason)
	m.settledWithoutCompletionLocked(record, identity)
}

func (m *sessionRelays) completedLocked(record *relayRecord, identity *relayIdentity, answered countedDelivery) {
	m.receiptLocked(record, identity, answered)
	m.outcomes().done(answered)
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

func (m *sessionRelays) acknowledgedLocked(record *relayRecord, identity *relayIdentity) {
	if !m.heldLocked(record, identity) {
		if identity != nil && identity.phase == relayPhaseCompleted {
			identity.phase = relayPhaseFinished
			m.receiptAfterAckLocked(record, identity)
		}
		return
	}
	added := false
	switch identity.phase {
	case relayPhaseUnsent, relayPhaseSent, relayPhaseSettled:
		identity.phase, added = relayPhaseAcknowledged, true
	case relayPhaseCompleted:
		identity.phase = relayPhaseFinished
	}
	m.settleLocked(record, identity)
	identity.nakPending = false
	m.receiptAfterAckLocked(record, identity)
	m.dropFinishedLocked(record, identity)
	if added {
		m.boundAcknowledgedLocked(record)
	}
}

func (m *sessionRelays) boundAcknowledgedLocked(record *relayRecord) {
	if m.acknowledgedKept == 0 || len(record.identities) <= m.acknowledgedKept {
		return
	}
	kept := 0
	var oldest *relayIdentity
	for _, identity := range record.identities {
		if identity.phase != relayPhaseAcknowledged {
			continue
		}
		kept++
		if oldest == nil || identity.key.seq < oldest.key.seq {
			oldest = identity
		}
	}
	if kept > m.acknowledgedKept {
		m.outcomes().historyEvicted()
		m.dropIdentityLocked(record, oldest)
	}
}

type relayHeldMessage struct {
	record   *relayRecord
	key      relayIdentityKey
	identity *relayIdentity
}

func (m *sessionRelays) messageHeld(run *relayRun, streamID string, seq uint64) relayHeldMessage {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	key := relayIdentityKey{streamID: streamID, seq: seq}
	return relayHeldMessage{record: run.relay, key: key, identity: run.relay.messageLocked(key)}
}

func (m *sessionRelays) acknowledged(held relayHeldMessage) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	m.heldAcknowledgedLocked(held)
}

func (m *sessionRelays) heldAcknowledgedLocked(held relayHeldMessage) {
	if held.record != nil {
		delete(held.record.unacked, held.key)
	}
	m.acknowledgedLocked(held.record, held.identity)
}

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
	if record == nil || identity == nil || !identity.phase.completed() || identity.role != relayRoleOwed ||
		!identity.phase.acknowledged() && !record.ended && !m.heldLocked(record, identity) {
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
	identity.lastCopySent = true
	m.receiptAfterAckLocked(record, identity)
	m.dropIdentityLocked(record, identity)
}

type relayRemoval uint8

const (
	relayRemovalNotFound relayRemoval = iota
	relayRemovalBelowFirst
)

func (m *sessionRelays) dropRemovedLocked(record *relayRecord, identity *relayIdentity) {
	if !identity.phase.acknowledged() {
		if record.unacked == nil {
			record.unacked = map[relayIdentityKey]bool{}
		}
		record.unacked[identity.key] = identity.nakPending
	}
	m.dropAfterReceiptCheckLocked(record, identity)
}

func (m *sessionRelays) removedLocked(record *relayRecord, identity *relayIdentity, how relayRemoval, owed bool) bool {
	switch {
	case identity.phase == relayPhaseUnsent:
		m.settleLocked(record, identity)
		m.dropRemovedLocked(record, identity)
	case owed && !identity.phase.acknowledged():
		m.settleLocked(record, identity)
		m.dropRemovedLocked(record, identity)
		return true
	case how == relayRemovalBelowFirst && !owed:
		m.dropRemovedLocked(record, identity)
	}
	return false
}

func (m *sessionRelays) owesRoleReceipt(frame *relayFrame) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if frame.identity == nil {
		return frame.receipt != nil && frame.wholeDone && !frame.folded
	}
	return frame.identity.role == relayRoleOwed
}

func (m *sessionRelays) receiptInFrameLocked(frame *relayFrame) *relayRoleReceipt {
	if frame.identity == nil {
		if frame.receipt != nil && frame.wholeDone && !frame.folded {
			return frame.receipt
		}
		return nil
	}
	return m.receiptClaimLocked(frame.relay, frame.identity)
}

func (m *sessionRelays) receiptResultLocked(record *relayRecord, identity *relayIdentity, frame *relayFrame, result roleReceiptResult) (roleReceiptResult, string) {
	answer := bus.RelayReplyDone
	switch {
	case frame == nil || identity != nil && identity.phase.acknowledged():
		answer = ""
	case result == roleReceiptNotStored && frame.delivered < relayReceiptDeliveries && (identity == nil || !identity.lastCopySent):
		if identity != nil {
			identity.role = relayRoleOwed
		}
		return roleReceiptAgain, bus.RelayReplyNak
	}
	if identity != nil {
		identity.role = relayRoleSent
		if record.receipting[identity.key] == identity {
			delete(record.receipting, identity.key)
		}
		m.dropFinishedLocked(record, identity)
	}
	return result, answer
}

func (m *sessionRelays) refusedLocked(identity *relayIdentity, refused countedDelivery, reason string) {
	if identity.refused {
		return
	}
	identity.refused = true
	m.outcomes().refused(refused, reason)
}

func (m *sessionRelays) refuse(run *relayRun, streamID string, msg bus.SessionMessage, role, reason string, acked bool, held relayHeldMessage) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record, identity := m.messageIdentityLocked(run, streamID, msg)
	if identity != nil {
		record.notePassedLocked(identity.key, msg.Subject)
	}
	if identity != nil && !identity.phase.settled() {
		m.refusedLocked(identity, countedDelivery{streamSeq: msg.StreamSeq, subject: msg.Subject, role: role,
			session: run.sessionID, deliveryCount: msg.Delivered}, reason)
	}
	if !acked {
		return
	}
	m.acknowledgedLocked(record, identity)
	if held.identity == identity {
		held.identity = nil
	}
	m.heldAcknowledgedLocked(held)
	m.withheldLocked(record, streamID, msg.StreamSeq)
}
