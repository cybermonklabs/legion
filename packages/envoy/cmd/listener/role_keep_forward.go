package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func keptUnderCallersKey(stored bus.StoredMessage, item contracts.Envelope) bool {
	return stored.Keep.Keyed && item.Source != "dispatch" && !contracts.IsLegionOutboxKey(item.DedupeKey)
}

func callersForwardKey(item contracts.Envelope) string {
	return roleForwardDedupePrefix + item.DedupeKey
}

func forwardKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, handed roleForward, forward contracts.Envelope) (duplicate bool, err error) {
	subject := contracts.LegacyAgentSubject(handed.sessionID)
	keep := stored.Keep
	keep.Keyed, keep.Attempt, keep.Since = false, 0, keptCopyStart(stored)
	keep.OriginDropped = originDropReport(cfg, originCopyDrain, keep.Origin)
	send := func(msgID string) (bus.StoredAck, error) {
		keep.Receipt = keptCopyReceipt(role, msgID, stored, handed.item)
		return cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), keep)
	}
	var ack bus.StoredAck
	msgID, callersKey := handed.msgID(subject), keptUnderCallersKey(stored, handed.item)
	if callersKey {
		msgID = bus.ForwardMsgID(handed.item.EventID, subject)
		keyed, taken := bus.KeyedMsgID(forward, subject), false
		if ack, err = send(keyed); err == nil && ack.Duplicate && !bus.KeyNamesTheMessage(handed.item) {
			if taken, err = keyHoldsAnotherMessage(ctx, cfg, subject, forward, ack.Sequence); err != nil {
				return true, err
			}
		}
		if callersKey = !taken && !errors.Is(err, bus.ErrTooLarge); callersKey {
			msgID = keyed
		}
	}
	if !callersKey {
		ack, err = send(msgID)
	}
	if err != nil || !ack.Duplicate {
		return false, err
	}
	return true, forwardPastLateFrame(ctx, cfg, role, handed.sessionID, keep, forward, msgID, ack.Sequence)
}

func keyHoldsAnotherMessage(ctx context.Context, cfg listenerDeliveryHandlerConfig, subject string, forward contracts.Envelope, seq uint64) (bool, error) {
	held, _, err := storedCopy(ctx, cfg.client, subject, forward, seq)
	if err != nil {
		return false, err
	}
	return held.EventID != forward.EventID && (held.Source != forward.Source || held.SourceSession != forward.SourceSession ||
		held.Topic != forward.Topic || held.PayloadSummary != forward.PayloadSummary || held.Payload != forward.Payload), nil
}

func forwardPastLateFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, walked bus.Keep, forward contracts.Envelope, msgID string, seq uint64) error {
	subject := contracts.LegacyAgentSubject(holder)
	for {
		frame, stored, err := readStoredFrame(ctx, cfg.client, cfg.takeoverFaults, subject, forward, seq)
		if err != nil {
			return err
		}
		if dispatchWrote(frame, stored) {
			entry, err := bucketSessionEntry(ctx, cfg.clk(), cfg.sessions, holder, listenerClaimReadTimeout)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return fmt.Errorf("read where session %s began to read: %w", holder, err)
			}
			if err == nil && entry.ConsumerHoldsStored(stored.Sequence) {
				return nil
			}
		}
		withdrawn, err := lateFrameWithdrawn(ctx, cfg, frame, stored, role)
		if err != nil || !withdrawn {
			return err
		}
		frame.HolderEpoch = forward.HolderEpoch
		frame, keep := sentAgain(frame, bus.ForwardKeep(walked.Origin, stored.Keep), cfg.now())
		forward, msgID = frame, withdrawnForwardMsgID(msgID, seq)
		keep.OriginDropped = walked.OriginDropped
		ack, err := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), keep)
		if err != nil || !ack.Duplicate {
			return err
		}
		seq = ack.Sequence
	}
}
