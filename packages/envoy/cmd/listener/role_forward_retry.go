package main

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
)

// answeredLateForward answers forwarded, which the stream acknowledged storing (ack) for the send's
// holder, when this attempt stored it and the stream stored it later than the fence and this
// route's budget after resolvedAt, the resolution that chose that holder
// (roles.ForwardStoredTooLate), and reports whether it answered. Only a frame this attempt stored
// is judged here: a new copy, or a duplicate of a send of this attempt that went out unanswered
// (bus.StoredAck.Resent). A frame another send stored, which this attempt met as a duplicate, is
// never withdrawn here: sendToRole settles it (standing, lateFrameWithdrawn), which reads the
// stream's answer against any mark its own sender writes. The listener's own clock at the
// acknowledgement is the first test, which a forward stored in time passes with no read. A forward
// that test finds late is read back (readStoredFrame) and judged by the stream's own time of the
// store: late only when that time is late for resolvedAt too and the frame passes frameStoredLate,
// so every withdrawn frame is one a duplicate reads the kept lane for (lateFrameWithdrawn). A
// frame that is not late answers nothing here, and a read that fails is the 503 maybe_stored
// (maybeStored), since the frame may stand or be late. A late one is answered by what its
// withdrawal finds (withdrawLateForward says the rule) on the kept lane of the frame's own role
// (frameRole), by which the session relay and a takeover pass copy it: a withdrawn forward is the
// 504 delivery_failed a send whose window ended gets (deliveryFailed), its error wrapping
// roles.ErrForwardStoredTooLate, so every client that retries a 504 sends the message again and
// the retry resolves the holder afresh; a forward that could be neither withdrawn nor left
// standing is the 503 maybe_stored, since a takeover may still copy it or no pass may ever copy
// it; and a forward the frame's role's holder still holds the role for, or that a takeover's copy
// already carries, answers nothing here, and the send is answered as delivered. The forward
// stored a copy, which marked the charge (sendToRole), and the route's record holds no forward
// for an answered one (confirm), so its retry is judged as a first send. A retry that resolves the
// same holder meets the withdrawn frame as a duplicate of its forward, finds the mark and forwards
// the frame again past it (sendToRole, standing).
func (s *roleSend) answeredLateForward(ctx context.Context, resolvedAt time.Time, forwarded contracts.Envelope, ack bus.StoredAck) bool {
	if ack.Duplicate && !ack.Resent {
		return false
	}
	if !roles.ForwardStoredTooLate(resolvedAt, s.d.delivery.now(), sendRequestBudget) {
		return false
	}
	seq := ack.Sequence
	// The read has roleForwardTimeout of its own, as the withdrawal's own steps do: the send's
	// window may have ended while the stream stored the forward.
	readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), roleForwardTimeout)
	frame, storedAt, err := readStoredFrame(readCtx, s.d.client, s.d.delivery.takeoverFaults, contracts.LegacyAgentSubject(s.holder), forwarded, seq)
	cancelRead()
	if err != nil {
		// The read's error names the holder's agent subject, which the edge answers only for a
		// holder its scope shows (shownForwardError).
		s.maybeStored(s.shownForwardError("edge listener could not read back a role forward acknowledged past its fence; its answer names no holder",
			fmt.Errorf("%w: role %s: event %s was acknowledged for its holder %s past its fence, and the forward could not be read back to tell when the stream stored it: %v",
				bus.ErrUnacknowledged, s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), err)))
		return true
	}
	if !roles.ForwardStoredTooLate(resolvedAt, storedAt, sendRequestBudget) || !frameStoredLate(frame, storedAt) {
		return false
	}
	late := fmt.Errorf("role %s: event %s was stored for its holder %s %s after that holder was resolved: %w",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), storedAt.Sub(resolvedAt).Round(time.Second), roles.ErrForwardStoredTooLate)
	withdrawn, err := withdrawLateForward(ctx, *s.d.delivery, frameRole(frame, s.role), s.holder, frame, seq)
	switch {
	case err != nil:
		s.maybeStored(fmt.Errorf("%w: %w, and it could not be withdrawn, so a takeover may still copy it: %w", bus.ErrUnacknowledged, late, err))
	case withdrawn:
		s.deliveryFailed(late.Error())
	default:
		return false
	}
	return true
}

// pastWithdrawn is what a send forwards once it has met a withdrawn frame (sendToRole,
// lateFrameWithdrawn): the frame the stream held, read back with its forward mark (heldCopy),
// the holder it was withdrawn on, and the Nats-Msg-Id past it there (withdrawnForwardMsgID). met
// is whether the send has met one; the zero value forwards the send's own envelope.
//
// The send forwards that frame, with its first sender's event id, rather than its own envelope,
// and goes on forwarding it if a later pass resolves another holder: a holder that did read the
// withdrawn frame - its relay sent it before the role moved, or sends it now, the role back with
// it before its relay read it - and a holder a takeover hands a copy of an unread forward past it,
// are handed one event twice, which a host shows once (packages/envoy-client delivery.ts,
// createDeliveryDedupe), as it shows a takeover's copy of a frame it read.
type pastWithdrawn struct {
	frame  contracts.Envelope
	holder string
	msgID  string
	met    bool
}

func (p pastWithdrawn) forward(forwarded contracts.Envelope, holder, subject string) (contracts.Envelope, string) {
	switch {
	case !p.met:
		return forwarded, bus.ForwardMsgID(forwarded.DedupeKey, subject)
	case holder == p.holder:
		return p.frame, p.msgID
	}
	return p.frame, bus.ForwardMsgID(p.frame.DedupeKey, subject)
}

// standing reads back the forward the stream holds at seq on the holder's agent subject, which a
// duplicate acknowledgement or the route's record named (heldCopy), with the time the stream
// stored it, and whether a late send's withdrawal mark stands for it (lateFrameWithdrawn): at once
// not for a frame no withdrawal can have marked (frameStoredLate), and for a late one as the
// stream answers the frame's takeover copy on the kept lane of the role the frame itself names (a
// send under a key the sender used for another role meets that role's frame). A read that fails is
// answered here, and answered reports it: a copy that cannot be read as heldCopy answers it, and a
// late frame whose mark cannot be settled as the 503 maybe_stored under lateFrameUnsettledPrefix
// (maybeStored), never 200, since the frame may stand for its holder or reach no session, and the
// sender's retry asks the stream again.
func (s *roleSend) standing(ctx context.Context, seq uint64) (held contracts.Envelope, withdrawn, answered bool) {
	held, storedAt, read := s.heldCopy(ctx, s.holder, seq)
	if !read {
		return held, false, true
	}
	withdrawn, err := lateFrameWithdrawn(ctx, *s.d.delivery, held, seq, storedAt, s.role)
	if err != nil {
		s.maybeStored(err)
		return held, false, true
	}
	return held, withdrawn, false
}

const withdrawnFrameMark = ":past-withdrawn:"

// withdrawnForwardMsgID is the Nats-Msg-Id of a forward past the frame the stream holds at seq
// under msgID, a frame a withdrawal mark stands for (lateFrameWithdrawn): msgID, then
// withdrawnFrameMark and seq. Every send of the key that meets that frame - a retry, on any
// listener, after a restart - derives the same id from it, so the stream stores the forward past
// it once and answers each later one a duplicate of it: the holder is handed the message once
// however many retries meet the frame, where an id of each send's own would store a copy for each.
// A frame stored under this id and withdrawn in turn gives the next id from its own sequence, so
// the ids of one message to one holder follow one chain. The id names an agent subject's frame,
// whose id no reader parses: a takeover's copy and a withdrawal mark take theirs from the frame's
// dedupe key and sequence (takenFrameMsgID).
func withdrawnForwardMsgID(msgID string, seq uint64) string {
	return msgID + withdrawnFrameMark + strconv.FormatUint(seq, 10)
}
