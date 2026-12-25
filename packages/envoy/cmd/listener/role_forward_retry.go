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

func (s *roleSend) answeredLateForward(ctx context.Context, resolvedAt time.Time, forwarded contracts.Envelope, msgID string, ack bus.StoredAck) (answered bool, past *pastWithdrawn) {
	if ack.Duplicate && !ack.Resent {
		return false, nil
	}
	if !roles.ForwardStoredTooLate(resolvedAt, s.d.delivery.now(), listenerSendRequestBudget) {
		return false, nil
	}
	seq := ack.Sequence
	readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), roleForwardTimeout)
	original, err := readStoredFrame(readCtx, s.d.client, s.d.delivery.takeoverFaults, contracts.LegacyAgentSubject(s.holder), forwarded, seq)
	cancelRead()
	if err != nil {
		s.maybeStored(s.shownForwardError("edge listener could not read back a role forward acknowledged past its fence; its answer names no holder",
			fmt.Errorf("%w: role %s: event %s was acknowledged for its holder %s past its fence, and the forward could not be read back to tell when the stream stored it: %v",
				bus.ErrUnacknowledged, s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), err)))
		return true, nil
	}
	frame, storedAt := original.frame, original.stored.Time
	if !roles.ForwardStoredTooLate(resolvedAt, storedAt, listenerSendRequestBudget) || !frameStoredLate(frame, storedAt) {
		return false, nil
	}
	late := fmt.Errorf("role %s: event %s was stored for its holder %s %s after that holder was resolved: %w",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), storedAt.Sub(resolvedAt).Round(time.Second), roles.ErrForwardStoredTooLate)
	withdrawn, err := withdrawLateForward(ctx, *s.d.delivery, frameRole(frame, s.role), s.holder, frame, seq, original.stored.Keep)
	switch {
	case err != nil:
		s.maybeStored(fmt.Errorf("%w: %v, and it could not be withdrawn: %v", errLateFrameUnsettled, late, err))
		return true, nil
	case withdrawn:
		return false, &pastWithdrawn{frame: frame, holder: s.holder, msgID: withdrawnForwardMsgID(msgID, seq), keep: original.stored.Keep}
	}
	return false, nil
}

type pastWithdrawn struct {
	frame  contracts.Envelope
	holder string
	msgID  string
	keep   bus.Keep
}

func (p pastWithdrawn) forward(forwarded contracts.Envelope, holder, subject string) (contracts.Envelope, string) {
	if p.msgID == "" {
		return forwarded, bus.ForwardMsgID(bus.MsgIDKey(forwarded).String(), subject)
	}
	if holder == p.holder {
		return p.frame, p.msgID
	}
	return p.frame, bus.ForwardMsgID(bus.MsgIDKey(p.frame).String(), subject)
}

func (s *roleSend) standing(ctx context.Context, seq uint64) (held roleStoredFrame, withdrawn, answered bool) {
	held, read := s.heldCopy(ctx, s.holder, seq)
	if !read {
		return held, false, true
	}
	var err error
	if frameStoredLate(held.frame, held.stored.Time) {
		withdrawn, err = lateFrameWithdrawn(ctx, *s.d.delivery, held.frame, held.stored, s.role)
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

func withdrawnForwardMsgID(msgID string, seq uint64) string {
	return msgID + withdrawnFrameMark + strconv.FormatUint(seq, 10)
}

const lateFrameAge = roles.ForwardFenceAge + sendRequestBudget

const streamClockAllowance = time.Minute

func frameStoredLate(frame contracts.Envelope, storedAt time.Time) bool {
	if frame.KeptAt != nil {
		return false
	}
	return storedAt.Sub(time.UnixMilli(frame.IssuedAt)) >= lateFrameAge-streamClockAllowance
}

func promptIndexEligible(frame contracts.Envelope, storedAt time.Time) bool {
	return frame.KeptAt == nil && !frameStoredLate(frame, storedAt)
}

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

var errLateFrameUnsettled = errors.New("whether a frame stands was not settled")

var errLateFrameKeyConflict = errors.New("the key names another role's withdrawn forward; use a new key for a different message")

func lateFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, stored bus.StoredMessage, role string) (bool, error) {
	if !frameStoredLate(frame, stored.Time) {
		return false, nil
	}
	verdict, err := lateFrameCopy(ctx, cfg, frame, stored, role)
	return verdict == lateMarkStands, err
}

type lateCopyVerdict int

const (
	lateCopyStored lateCopyVerdict = iota + 1
	lateCopyStood
	lateMarkStands
)

func (v lateCopyVerdict) copyLabel() string {
	if v == lateCopyStored {
		return "stored"
	}
	return "stood"
}

func lateFrameCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, stored bus.StoredMessage, role string) (lateCopyVerdict, error) {
	seq := stored.Sequence
	requestedRole := role
	role = frameRole(frame, role)
	if cfg.edge != nil {
		return 0, fmt.Errorf("%w: the frame at sequence %d was stored late, and an edge listener stores no copy on role %s's kept lane to ask the stream whether it was withdrawn",
			errLateFrameUnsettled, seq, role)
	}
	faults := cfg.takeoverFaults.faults()
	copyCtx, cancelCopy := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
	defer cancelCopy()
	var ack bus.StoredAck
	var err error
	if faults.lateCopyPublish != nil {
		err = faults.lateCopyPublish(role, seq)
	}
	if err == nil {
		ack, err = keepTakenRoleFrame(copyCtx, cfg, role, frame, seq, takenFrameKeep(stored.Keep, frame, stored.Time))
	}
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errLateFrameUnsettled, err)
	}
	verdict := lateCopyStored
	if ack.Duplicate {
		readCtx, cancelRead := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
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
