package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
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
	if !roles.ForwardStoredTooLate(resolvedAt, s.d.delivery.now(), listenerSendRequestBudget) {
		return false
	}
	seq := ack.Sequence
	// The read has roleForwardTimeout of its own, as the withdrawal's own steps do: the send's
	// window may have ended while the stream stored the forward.
	readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), roleForwardTimeout)
	original, err := readStoredFrame(readCtx, s.d.client, s.d.delivery.takeoverFaults, contracts.LegacyAgentSubject(s.holder), forwarded, seq)
	cancelRead()
	if err != nil {
		// The read's error names the holder's agent subject, which the edge answers only for a
		// holder its scope shows (shownForwardError).
		s.maybeStored(s.shownForwardError("edge listener could not read back a role forward acknowledged past its fence; its answer names no holder",
			fmt.Errorf("%w: role %s: event %s was acknowledged for its holder %s past its fence, and the forward could not be read back to tell when the stream stored it: %v",
				bus.ErrUnacknowledged, s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), err)))
		return true
	}
	frame, storedAt := original.frame, original.stored.Time
	if !roles.ForwardStoredTooLate(resolvedAt, storedAt, listenerSendRequestBudget) || !frameStoredLate(frame, storedAt) {
		return false
	}
	late := fmt.Errorf("role %s: event %s was stored for its holder %s %s after that holder was resolved: %w",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), storedAt.Sub(resolvedAt).Round(time.Second), roles.ErrForwardStoredTooLate)
	// The withdrawal's steps take the send's context with its cancel and deadline off, each with a
	// bound of its own (withdrawLateForward): the send's window may have ended while the stream
	// stored the forward.
	withdrawn, err := withdrawLateForward(context.WithoutCancel(ctx), *s.d.delivery, frameRole(frame, s.role), s.holder, frame, seq, original.stored.Keep)
	switch {
	case err != nil:
		s.maybeStored(fmt.Errorf("%w: %v, and it could not be withdrawn: %v", errLateFrameUnsettled, late, err))
	case withdrawn:
		s.deliveryFailed(late.Error())
	default:
		return false
	}
	return true
}

// pastWithdrawn is what a send forwards once it has met a withdrawn frame (sendToRole,
// lateFrameWithdrawn): the frame the stream held, read back with its forward mark (heldCopy)
// and keep headers, the holder it was withdrawn on, and the message ID past it there
// (withdrawnForwardMsgID). With no message ID the send forwards its own envelope and keep time.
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
	keep   bus.Keep
}

func (p pastWithdrawn) forward(forwarded contracts.Envelope, holder, subject string) (contracts.Envelope, string) {
	if p.msgID == "" {
		return forwarded, bus.ForwardMsgID(forwarded.DedupeKey, subject)
	}
	if holder == p.holder {
		return p.frame, p.msgID
	}
	return p.frame, bus.ForwardMsgID(p.frame.DedupeKey, subject)
}

// standing reads the actual acknowledged agent frame, retaining its message id, keep headers and
// store time. It checks a late frame's withdrawal through lateFrameWithdrawn, on the kept lane of
// the frame's own role: a send under a key the sender used for another role meets that role's
// frame. A prompt frame's withdrawal is its exact index fact, which the shared recovery reads and
// settles (settleRoleStoredCopy); the fact is observational until validated recovery stores the
// canonical replacement. A failed read or recovery answers 503; a confirmed withdrawal for another
// requested role retains the 409 key conflict (frameUnsettled): the sender must use a new key for
// a new message.
func (s *roleSend) standing(ctx context.Context, seq uint64) (held roleStoredFrame, withdrawn, answered bool) {
	held, read := s.heldCopy(ctx, s.holder, seq)
	if !read {
		return held, false, true
	}
	var err error
	if frameStoredLate(held.frame, held.stored.Time) {
		withdrawn, err = lateFrameWithdrawn(context.WithoutCancel(ctx), *s.d.delivery, held.frame, held.stored, s.role)
	} else {
		held, _, err = settleRoleStoredCopy(ctx, *s.d.delivery, held, s.role, s.holder)
	}
	if err != nil {
		s.frameUnsettled(err)
		return held, false, true
	}
	return held, withdrawn, false
}

// frameUnsettled answers a send whose stored frame's withdrawal state did not settle (standing,
// deliveredHeld): a withdrawal for another requested role is the 409 key conflict, which names the
// holder this send resolved; every other failure is the 503 a frame that cannot be confirmed gets
// (maybeStored).
func (s *roleSend) frameUnsettled(err error) {
	if errors.Is(err, errLateFrameKeyConflict) {
		s.record.holder = s.holder
		s.record.refuse(s.w, http.StatusConflict, outcomeForwardKeyConflict, err.Error())
		s.settle(sendDeliveryFailed)
		return
	}
	s.maybeStored(err)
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

const lateFrameAge = roles.ForwardFenceAge + sendRequestBudget

// streamClockAllowance is how far apart the stream's clock and a listener's may be: one minute,
// the allowance bus.KeptRoleClaimWindow rests on.
const streamClockAllowance = time.Minute

// frameStoredLate reports whether the stream stored frame, at storedAt (readStoredFrame), at least
// lateFrameAge less streamClockAllowance after the frame's own issued_at. It selects the existing
// late-frame arbitration on the role's kept lane: the publish route (answeredLateForward) and the
// role lane, for a copy stored past its fence (judgeStoredForward), withdraw a frame there only
// when it passes, and a duplicate (lateFrameWithdrawn) reads that lane only for such a frame. Every
// other unstamped frame is a prompt original, whose one withdrawal is the role lane's of a copy on
// the subject of a pinned holder whose session has no record: that withdrawal is the exact index
// fact (publishPromptWithdrawal), which every prompt reader consults (promptFrameWithdrawn). The
// publish route builds its envelope, issued_at with it, before it resolves the holder its forward
// goes to, so a forward the stream stored late for a resolution of its own send passes, the
// allowance taking up the two clocks' difference. A frame the kept lane's drain forwarded, or
// Dispatch's outbox from a kept copy, carries the time the copy was kept (KeptAt) and the issued_at
// of a message that may have waited its keep window on the lane, so its issued_at says nothing of
// the forward: it never passes, and no writer marks it in either place.
func frameStoredLate(frame contracts.Envelope, storedAt time.Time) bool {
	if frame.KeptAt != nil {
		return false
	}
	return storedAt.Sub(time.UnixMilli(frame.IssuedAt)) >= lateFrameAge-streamClockAllowance
}

// promptIndexEligible reports whether an original is in the prompt withdrawal index's scope: not
// a kept copy stamped KeptAt and not stored late (frameStoredLate). Readers look a fact up, and
// the bootstrap writes one, only for such an original.
func promptIndexEligible(frame contracts.Envelope, storedAt time.Time) bool {
	return frame.KeptAt == nil && !frameStoredLate(frame, storedAt)
}

// readStoredFrame retains the exact acknowledged record, with its store time and keep headers,
// beside its decoded envelope, whether the send stored it or met it as a duplicate. The storedAt
// seam changes only its time; its subject, sequence and message id remain the server's.
func readStoredFrame(ctx context.Context, reader storedReader, hooks *takeoverFaultHooks, subject string, item contracts.Envelope, seq uint64) (roleStoredFrame, error) {
	frame, stored, err := storedCopy(ctx, reader, subject, item, seq)
	if err != nil {
		return roleStoredFrame{}, err
	}
	stored.Time = hooks.frameStoredAt(subject, seq, stored.Time)
	return roleStoredFrame{frame: frame, stored: stored}, nil
}

func frameRole(frame contracts.Envelope, fallback string) string {
	if role, ok := roleOfLaneTopic(frame.Topic); ok {
		return role
	}
	return fallback
}

// errLateFrameUnsettled means a stored forward cannot be confirmed for the requested role. The
// recovery reads of lateFrameWithdrawn wrap their cause with it, so a caller holding a guard can
// let it go and retry a loss of the connection; the response remains 503 maybe_stored even if the
// recovery operation was refused.
var errLateFrameUnsettled = errors.New("whether a frame stands was not settled")

var errLateFrameKeyConflict = errors.New("the key names another role's withdrawn forward; use a new key for a different message")

// lateFrameWithdrawn reports whether a withdrawal mark (withdrawLateForward) stands for frame, the
// role forward the stream holds on a holder's agent subject as read by readStoredFrame, for
// a forward the stream answered a duplicate of it: the publish route's
// (sendToRole) and the kept lane drain's (walkKeptRole). role is the role of the send or the lane
// that met it, which names the frame's role where its topic names none (frameRole). A mark stands
// only for a frame the stream stored late (frameStoredLate), so every other frame is not
// withdrawn, at any age, with no read. A late frame is withdrawn when lateFrameCopy finds its mark.
func lateFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, stored bus.StoredMessage, role string) (bool, error) {
	if !frameStoredLate(frame, stored.Time) {
		return false, nil
	}
	verdict, err := lateFrameCopy(ctx, cfg, frame, stored, role)
	return verdict == lateMarkStands, err
}

// lateCopyVerdict is what lateFrameCopy's publish found under a late frame's arbitration id: its
// own copy stored, a copy that already stood, or the frame's withdrawal mark. Its zero value is no
// verdict, the one an error returns with.
type lateCopyVerdict int

const (
	lateCopyStored lateCopyVerdict = iota + 1
	lateCopyStood
	lateMarkStands
)

// copyLabel is the copy label of envoy_role_late_acceptances_total and of recovery's acceptance
// line for a verdict that lets recovery accept.
func (v lateCopyVerdict) copyLabel() string {
	if v == lateCopyStored {
		return "stored"
	}
	return "stood"
}

// lateFrameCopy is main's copy check of frame, a frame the stream stored late (frameStoredLate),
// as read by readStoredFrame: lateFrameWithdrawn's for a duplicate a send or the kept lane drain
// met, and recovery's before it accepts a late replacement (passLateReplacement). role names the
// frame's role where its topic names none (frameRole).
//
// It publishes the frame's takeover copy (keepTakenRoleFrame) with the
// frame's keep headers on that keep time's lane of the frame's role, under the message id
// that the frame's mark, the session relay's copy and a takeover pass's copy all take
// (takenFrameMsgID), and the stream decides by which it stored first:
//   - It stores the copy: no mark can land after it, and the copy stands, which a handover of the
//     lane hands the role's holder (startHandover). lateCopyStored.
//   - It answers a duplicate: the message at the sequence it names (keptMarkAt) is the mark
//     (lateMarkStands), or a copy, which stands, whatever its age (lateCopyStood): nothing on the
//     lane tells a copy the walk handed to a holder from one whose keep ended with no holder, and
//     a copy that reached another session must not be handed out again. A handover of its lane
//     is started too, since the copy may be this publish's own, its answer lost.
//
// That is one publish and at most one read, however long the lane is. A copy that stands hands the
// role's holder the frame's message under the frame's event id, so a holder whose own consumer
// holds the frame too is sent the message twice under that one id, which its host shows once
// (packages/envoy-client delivery.ts, createDeliveryDedupe). An edge listener stores nothing on a
// kept lane (natsgrant.Edge), so it settles no late frame. A failure to settle the frame returns
// errLateFrameUnsettled. A mark for a different role returns errLateFrameKeyConflict. The publish
// and read each have roleForwardTimeout on the listener's clock and end by ctx, whichever comes
// first: the publish route passes its send's context with the cancel and deadline taken off, as the
// send's window may be ending (roleSend.standing); the kept lane's walk its window; the role lane
// its stop context; recovery its own, as its forwards take it (recoverRoleStoredFrame).
func lateFrameCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, stored bus.StoredMessage, role string) (lateCopyVerdict, error) {
	seq := stored.Sequence
	requestedRole := role
	role = frameRole(frame, role)
	if cfg.edge != nil {
		return 0, fmt.Errorf("%w: the frame at sequence %d was stored late, and an edge listener stores no copy on role %s's kept lane to ask the stream whether it was withdrawn",
			errLateFrameUnsettled, seq, role)
	}
	faults := cfg.takeoverFaults.faults()
	copyCtx, cancelCopy := clock.WithShownTimeout(cfg.clk(), ctx, roleForwardTimeout)
	defer cancelCopy()
	var ack bus.StoredAck
	var err error
	if faults.lateCopyPublish != nil {
		err = faults.lateCopyPublish(role, seq)
	}
	if err == nil {
		ack, err = keepTakenRoleFrame(copyCtx, cfg, role, frame, seq, stored.Keep)
	}
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errLateFrameUnsettled, err)
	}
	verdict := lateCopyStored
	if ack.Duplicate {
		readCtx, cancelRead := clock.WithShownTimeout(cfg.clk(), ctx, roleForwardTimeout)
		defer cancelRead()
		withdrawn := false
		if faults.lateMarkRead != nil {
			err = faults.lateMarkRead(role, ack.Sequence)
		}
		if err == nil {
			withdrawn, err = keptMarkAt(readCtx, cfg, role, ack.Sequence)
		}
		if err != nil {
			return 0, fmt.Errorf("%w: %w", errLateFrameUnsettled, err)
		}
		if withdrawn && role != requestedRole {
			return 0, errLateFrameKeyConflict
		}
		verdict = lateCopyStood
		if withdrawn {
			verdict = lateMarkStands
		}
	}
	if verdict != lateMarkStands {
		startHandover(cfg, role, runKeptRoleDrain)
	}
	cfg.logger.Info("listener read whether a late role forward a duplicate met still stands",
		slog.String("role", role),
		slog.String("event_id", frame.EventID),
		slog.Uint64("forward_sequence", seq),
		slog.Uint64("kept_sequence", ack.Sequence),
		slog.Bool("copy_stored", !ack.Duplicate),
		slog.Bool("withdrawn", verdict == lateMarkStands))
	return verdict, nil
}
