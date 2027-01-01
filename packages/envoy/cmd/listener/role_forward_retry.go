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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
)

func (s *roleSend) answeredLateForward(ctx context.Context, resolvedAt time.Time, forwarded contracts.Envelope, msgID string, sent bus.Keep, ack bus.StoredAck) (answered bool, past *pastWithdrawn) {
	if ack.Duplicate && !ack.Resent {
		return false, nil
	}
	if !roles.ForwardStoredTooLate(resolvedAt, s.d.delivery.now(), listenerSendRequestBudget) {
		return false, nil
	}
	seq := ack.Sequence
	readCtx, cancelRead := clock.WithShownTimeout(s.d.delivery.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
	frame, stored, err := readStoredFrame(readCtx, s.d.client, *s.d.delivery, contracts.LegacyAgentSubject(s.holder), forwarded, seq)
	cancelRead()
	if err != nil {
		s.maybeStored(s.shownForwardError("edge listener could not read back a role forward acknowledged past its fence; its answer names no holder",
			fmt.Errorf("%w: role %s: event %s was acknowledged for its holder %s past its fence, and the forward could not be read back to tell when the stream stored it: %w",
				bus.ErrUnacknowledged, s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), err)))
		return true, nil
	}
	storedAt := stored.Time
	if !roles.ForwardStoredTooLate(resolvedAt, storedAt, listenerSendRequestBudget) || !frameStoredLate(frame, stored) {
		return false, nil
	}
	role := roleframe.RoleOf(frame)
	if role == "" {
		return false, nil
	}
	late := fmt.Errorf("role %s: event %s was stored for its holder %s %s after that holder was resolved: %w",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), storedAt.Sub(resolvedAt).Round(time.Second), roles.ErrForwardStoredTooLate)
	withdrawn, err := withdrawLateForward(ctx, *s.d.delivery, role, s.holder, frame, seq, stored.Keep)
	switch {
	case err != nil:
		s.maybeStored(fmt.Errorf("%w: %v, and its withdrawal could not be confirmed: %v", errLateFrameUnsettled, late, err))
		return true, nil
	case withdrawn:
		return false, &pastWithdrawn{frame: frame, holder: s.holder, msgID: withdrawnForwardMsgID(msgID, seq), keep: keepPastWithdrawn(*s.d.delivery, originCopyRoute, sent, stored)}
	}
	return false, nil
}

type pastWithdrawn struct {
	frame  contracts.Envelope
	holder string
	msgID  string
	keep   bus.Keep
}

func (p pastWithdrawn) forward(forwarded contracts.Envelope, holder, subject string, resolvedAt time.Time) (contracts.Envelope, string, bus.Keep) {
	if p.msgID == "" {
		return forwarded, bus.KeyedMsgID(forwarded, subject), p.keep
	}
	frame, keep := sentAgain(p.frame, p.keep, resolvedAt)
	if holder == p.holder {
		return frame, p.msgID, keep
	}
	frame.DedupeKey = forwarded.DedupeKey
	return frame, bus.KeyedMsgID(frame, subject), keep
}

func sentAgain(frame contracts.Envelope, keep bus.Keep, at time.Time) (contracts.Envelope, bus.Keep) {
	frame.IssuedAt = at.UnixMilli()
	if !keep.Since.IsZero() {
		keep.Since = at
	}
	return frame, keep
}

func keepPastWithdrawn(cfg listenerDeliveryHandlerConfig, path string, sent bus.Keep, withdrawn bus.StoredMessage) bus.Keep {
	keep := withdrawn.Keep
	if _, onForm := contracts.PerSessionFormOf(keep.Origin); onForm {
		keep.OriginDropped = originDropReport(cfg, path, keep.Origin)
		return keep
	}
	keep.Origin, keep.OriginDropped = sent.Origin, sent.OriginDropped
	return keep
}

type pastPlanted struct{ sentAs, msgID string }

func (p pastPlanted) from(sentAs string) string {
	if p.sentAs != sentAs {
		return sentAs
	}
	return p.msgID
}

func (s *roleSend) planted(ctx context.Context, seq uint64) bool {
	if !s.d.client.SourceCheckEnabled() {
		return false
	}
	_, _, err := readStoredFrame(ctx, s.d.client, *s.d.delivery, contracts.LegacyAgentSubject(s.holder), s.forwardedTo(s.holder), seq)
	return errors.Is(err, errStoredCopyRefused)
}

func (s *roleSend) standing(ctx context.Context, seq uint64) (held contracts.Envelope, stored bus.StoredMessage, withdrawn, answered bool) {
	held, stored, read := s.heldCopy(ctx, s.holder, seq)
	if !read {
		return held, stored, false, true
	}
	if s.vouched != nil && dispatchWrote(held, stored) {
		return held, stored, false, false
	}
	withdrawn, err := lateFrameWithdrawn(ctx, *s.d.delivery, held, stored, s.role)
	if errors.Is(err, errLateFrameKeyConflict) {
		s.refuse(nil, func() {
			s.record.holder = s.holder
			s.record.refuse(s.w, http.StatusConflict, outcomeForwardKeyConflict, err.Error())
			s.settle(sendDeliveryFailed)
		})
		return held, stored, false, true
	}
	if err != nil {
		s.maybeStored(err)
		return held, stored, false, true
	}
	return held, stored, withdrawn, false
}

func dispatchWrote(frame contracts.Envelope, stored bus.StoredMessage) bool {
	return stored.Keep.Since.IsZero() && frame.Source == "dispatch" && bus.NamesDispatchEvent(frame.SourceEventID)
}

const withdrawnFrameMark = ":past-withdrawn:"

func withdrawnForwardMsgID(msgID string, seq uint64) string {
	return msgID + withdrawnFrameMark + strconv.FormatUint(seq, 10)
}

const lateFrameAge = roles.ForwardFenceAge + sendRequestBudget

const streamClockAllowance = time.Minute

func frameStoredLate(frame contracts.Envelope, stored bus.StoredMessage) bool {
	if frame.KeptAt != nil {
		return false
	}
	sentAt := stored.Keep.Since
	if sentAt.IsZero() {
		sentAt = time.UnixMilli(frame.IssuedAt)
	}
	return stored.Time.Sub(sentAt) >= lateFrameAge-streamClockAllowance
}

func underAnothersKey(cfg listenerDeliveryHandlerConfig, held, item contracts.Envelope) bool {
	return cfg.client.SourceCheckEnabled() && bus.MsgIDKey(held) != bus.MsgIDKey(item)
}

func readStoredFrame(ctx context.Context, reader copyReader, cfg listenerDeliveryHandlerConfig, subject string, item contracts.Envelope, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	frame, stored, err := storedCopy(ctx, reader, subject, item, seq)
	if err != nil {
		return frame, stored, err
	}
	stored.Time = cfg.takeoverFaults.frameStoredAt(subject, seq, stored.Time)
	if err := refuseForgedCopy(cfg, stored); err != nil {
		return frame, stored, err
	}
	if underAnothersKey(cfg, frame, item) {
		return frame, stored, fmt.Errorf("%w: sequence %d of %s is not its own: its key makes another message id", errStoredCopyRefused, seq, subject)
	}
	return frame, stored, nil
}

var errLateFrameUnsettled = errors.New("whether a frame stands was not settled")

var errLateFrameKeyConflict = errors.New("the key names another role's withdrawn forward; use a new key for a different message")

func lateFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, stored bus.StoredMessage, role string) (bool, error) {
	if !frameStoredLate(frame, stored) {
		return false, nil
	}
	seq := stored.Sequence
	requestedRole := role
	if role = roleframe.RoleOf(frame); role == "" {
		return false, nil
	}
	if cfg.edge != nil {
		return false, fmt.Errorf("%w: the frame at sequence %d was stored late, and an edge listener stores no copy on role %s's kept lane to ask the stream whether it was withdrawn",
			errLateFrameUnsettled, seq, role)
	}
	faults := cfg.takeoverFaults.faults()
	copyCtx, cancelCopy := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
	defer cancelCopy()
	var ack bus.StoredAck
	var err error
	withdrawn := false
	if faults.lateCopyPublish != nil {
		err = faults.lateCopyPublish(role, seq)
	}
	if err == nil {
		ack, err = keepTakenRoleFrameUnless(copyCtx, cfg, originCopyLate, role, frame, seq, takenFrameKeep(stored.Keep, frame, stored.Time), func(kept uint64) (stands bool, err error) {
			readCtx, cancelRead := clock.WithShownTimeout(cfg.clk(), context.WithoutCancel(ctx), roleForwardTimeout)
			defer cancelRead()
			withdrawn, stands, err = lateMarkAt(readCtx, cfg, role, kept)
			return stands, err
		})
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", errLateFrameUnsettled, err)
	}
	if withdrawn && role != requestedRole {
		return false, errLateFrameKeyConflict
	}
	if !withdrawn {
		startHandover(cfg, role, runKeptRoleDrain)
	}
	cfg.logger.Info("listener read whether a late role forward a duplicate met still stands",
		slog.String("role", role),
		slog.String("event_id", frame.EventID),
		slog.Uint64("forward_sequence", seq),
		slog.Uint64("kept_sequence", ack.Sequence),
		slog.Bool("copy_stored", !ack.Duplicate),
		slog.Bool("withdrawn", withdrawn))
	return withdrawn, nil
}
