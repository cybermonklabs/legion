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
	frame, stored, err := readStoredFrame(readCtx, s.d.client, s.d.delivery.takeoverFaults, contracts.LegacyAgentSubject(s.holder), forwarded, seq)
	cancelRead()
	if err != nil {
		s.maybeStored(s.shownForwardError("edge listener could not read back a role forward acknowledged past its fence; its answer names no holder",
			fmt.Errorf("%w: role %s: event %s was acknowledged for its holder %s past its fence, and the forward could not be read back to tell when the stream stored it: %v",
				bus.ErrUnacknowledged, s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), err)))
		return true, nil
	}
	storedAt := stored.Time
	if !roles.ForwardStoredTooLate(resolvedAt, storedAt, listenerSendRequestBudget) || !frameStoredLate(frame, storedAt) {
		return false, nil
	}
	late := fmt.Errorf("role %s: event %s was stored for its holder %s %s after that holder was resolved: %w",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), storedAt.Sub(resolvedAt).Round(time.Second), roles.ErrForwardStoredTooLate)
	withdrawn, err := withdrawLateForward(ctx, *s.d.delivery, frameRole(frame, s.role), s.holder, frame, seq, stored.Keep)
	switch {
	case err != nil:
		s.maybeStored(fmt.Errorf("%w: %v, and it could not be withdrawn: %v", errLateFrameUnsettled, late, err))
		return true, nil
	case withdrawn:
		return false, &pastWithdrawn{frame: frame, holder: s.holder, msgID: withdrawnForwardMsgID(msgID, seq), keep: bus.ForwardKeep(stored.Keep.Origin, stored.Keep)}
	}
	return false, nil
}

type pastWithdrawn struct {
	frame     contracts.Envelope
	holder    string
	msgID     string
	keep      bus.Keep
	lateFrame bool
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

type frameStanding uint8

const (
	frameStands frameStanding = iota
	frameWithdrawn
	frameCopyTooLarge
	frameAnswered
)

func (s *roleSend) standing(ctx context.Context, seq uint64) (contracts.Envelope, bus.StoredMessage, frameStanding) {
	held, stored, read := s.heldCopy(ctx, s.holder, seq)
	if !read {
		return held, stored, frameAnswered
	}
	standing, err := lateFrameWithdrawn(ctx, *s.d.delivery, lateFrameEnding(s.role, held, stored), stored.Time, s.role, &s.superseded)
	switch {
	case errors.Is(err, errLateFrameKeyConflict):
		s.record.holder = s.holder
		s.record.refuse(s.w, http.StatusConflict, outcomeForwardKeyConflict, err.Error())
		s.settle(sendDeliveryFailed)
		return held, stored, frameAnswered
	case err != nil:
		s.maybeStored(err)
		return held, stored, frameAnswered
	}
	return held, stored, standing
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

func readStoredFrame(ctx context.Context, reader storedReader, hooks *takeoverFaultHooks, subject string, item contracts.Envelope, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	frame, stored, err := storedCopy(ctx, reader, subject, item, seq)
	if err != nil {
		return frame, stored, err
	}
	stored.Time = hooks.frameStoredAt(subject, seq, stored.Time)
	return frame, stored, nil
}

func frameRole(frame contracts.Envelope, fallback string) string {
	if role, ok := roleOfLaneTopic(frame.Topic); ok {
		return role
	}
	return fallback
}

var errLateFrameUnsettled = errors.New("whether a frame stands was not settled")

var errLateFrameKeyConflict = errors.New("the key names another role's withdrawn forward; use a new key for a different message")

func lateFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, late endingCopy, storedAt time.Time, requestedRole string, superseded *supersededCopies) (frameStanding, error) {
	frame := late.item
	if !frameStoredLate(frame, storedAt) {
		return frameStands, nil
	}
	seq := late.id.sequence
	role := late.target.role
	if cfg.edge != nil {
		return frameStands, fmt.Errorf("%w: the frame at sequence %d was stored late, and an edge listener stores no copy on role %s's kept lane to ask the stream whether it was withdrawn",
			errLateFrameUnsettled, seq, role)
	}
	faults := cfg.takeoverFaults.faults()
	copyCtx, cancelCopy := context.WithTimeout(context.WithoutCancel(ctx), roleForwardTimeout)
	defer cancelCopy()
	var ack bus.StoredAck
	var err error
	if faults.lateCopyPublish != nil {
		err = faults.lateCopyPublish(role, seq)
	}
	if err == nil {
		ack, err = storeTakenCopy(copyCtx, cfg, role, late.item, late.id.msgID, late.id.keep)
	}
	holding, refusal := takenHeldByCopy, err
	mark := takenHeldByWithdrawal
	if role != requestedRole {
		mark = takenHeldByEnd
	}
	marked, markHolding, tooLarge, markErr := markTooLargeFrame(copyCtx, cfg, late, mark, err)
	if tooLarge {
		ack, holding, err = marked, markHolding, markErr
	}
	if err != nil {
		return frameStands, fmt.Errorf("%w: %w", errLateFrameUnsettled, err)
	}
	if ack.Duplicate && !tooLarge {
		readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), roleForwardTimeout)
		defer cancelRead()
		if faults.lateMarkRead != nil {
			err = faults.lateMarkRead(role, ack.Sequence)
		}
		if err == nil {
			holding, err = takenHoldingAt(readCtx, cfg, role, ack.Sequence)
		}
		if err != nil {
			return frameStands, fmt.Errorf("%w: %w", errLateFrameUnsettled, err)
		}
	}
	withdrawn := holding == takenHeldByWithdrawal
	if withdrawn && role != requestedRole {
		return frameStands, errLateFrameKeyConflict
	}
	if holding == takenHeldByCopy {
		startHandover(cfg, role, runKeptRoleDrain)
	}
	cfg.logger.Info("listener read whether a late role forward a duplicate met still stands",
		slog.String("role", role),
		slog.String("event_id", frame.EventID),
		slog.Uint64("forward_sequence", seq),
		slog.Uint64("kept_sequence", ack.Sequence),
		slog.Bool("copy_stored", !ack.Duplicate && !tooLarge),
		slog.Bool("withdrawn", withdrawn))
	switch {
	case !withdrawn:
		return frameStands, nil
	case tooLarge:
		superseded.take(cfg, late, refusal)
		return frameCopyTooLarge, nil
	}
	return frameWithdrawn, nil
}

func lateFrameEnding(role string, frame contracts.Envelope, stored bus.StoredMessage) endingCopy {
	return takenCopyEnding(frameRole(frame, role), frame, stored.Sequence, stored.Time, stored.Keep)
}
