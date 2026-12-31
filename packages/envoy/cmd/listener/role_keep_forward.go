package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/roleframe"
)

func keptUnderCallersKey(stored bus.StoredMessage, item contracts.Envelope) bool {
	return stored.Keep.Keyed && item.Source != "dispatch" && !contracts.IsLegionOutboxKey(item.DedupeKey)
}

func callersForwardKey(item contracts.Envelope) string {
	return roleForwardDedupePrefix + item.DedupeKey
}

func keptForwardKey(stored bus.StoredMessage, item contracts.Envelope, holder string) string {
	if keptUnderCallersKey(stored, item) {
		return callersForwardKey(item)
	}
	return contracts.RoleForwardDedupeKey(item, holder)
}

func forwardDigest(holder, sender, key string, forward contracts.Envelope) string {
	digest := sha256.New()
	var size [8]byte
	for _, part := range [...]string{
		holder, sender, key, forward.Source, forward.PayloadSummary, forward.Payload,
		forward.InReplyTo, forward.Supersedes, forward.Urgency, string(forward.ExpectsReply),
	} {
		binary.LittleEndian.PutUint64(size[:], uint64(len(part)))
		digest.Write(size[:])
		digest.Write(unsafe.Slice(unsafe.StringData(part), len(part)))
	}
	var sum [sha256.Size]byte
	return string(digest.Sum(sum[:0]))
}

func publisherNamesMessage(item contracts.Envelope) bool {
	return contracts.IsLegionOutboxKey(item.DedupeKey) || contracts.PublisherOwnsKey(item) && bus.KeyNamesTheMessage(item)
}

func recordForwarded(cfg listenerDeliveryHandlerConfig, holder string, item, forward contracts.Envelope, sequence uint64) {
	if sequence != 0 && !publisherNamesMessage(item) {
		cfg.dedupeCache.RecordForward(forwardDigest(holder, forward.SourceSession, item.DedupeKey, forward), holder, sequence)
	}
}

func holderTook(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, kept bus.StoredMessage) (bool, error) {
	admitted, refusal := copyrules.ReadStoredFrame(kept.Subject, kept.Data)
	if refusal != "" {
		return false, nil
	}
	frame, err := admitted.RoleFrame()
	if err != nil {
		return false, err
	}
	forward := frame.Envelope()
	if publisherNamesMessage(forward) {
		return true, nil
	}
	senders := []string{forward.SourceSession}
	if provenDaemons(forward, kept.Keep) {
		senders = append(senders, "")
	}
	for _, sender := range senders {
		recordedHolder, seq, recorded := cfg.dedupeCache.Forward(forwardDigest(holder, sender, forward.DedupeKey, forward))
		if !recorded || recordedHolder != holder || seq == 0 {
			continue
		}
		held, stored, err := readHoldersCopy(ctx, cfg, holder, seq)
		if err != nil {
			if errors.Is(err, errStoredCopyRefused) || sequenceGone(ctx, cfg.client, seq) {
				continue
			}
			return false, err
		}
		if (held.DedupeKey != callersForwardKey(forward) && held.DedupeKey != contracts.RoleForwardDedupeKey(forward, holder)) || !sameKeptMessage(forward, kept.Keep, held) {
			continue
		}
		if withdrawn, err := lateFrameWithdrawn(ctx, cfg, held, stored, frameRole(held, role)); err != nil || !withdrawn {
			return err == nil, err
		}
	}
	return false, nil
}

func readHoldersCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, holder string, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	subject := contracts.LegacyAgentSubject(holder)
	stored, err := readStoredAt(ctx, cfg.client, subject, seq)
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: %w", errStoredCopyUnread, err)
	}
	if stored.Subject != subject {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: the stream holds no copy for %s at sequence %d", errStoredCopyRefused, subject, seq)
	}
	admitted, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	if refusal != "" {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: sequence %d of %s: %s", errStoredCopyRefused, seq, subject, refusal)
	}
	held, err := roleframe.DecodeEnvelope(admitted.Data())
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: decode sequence %d of %s: %v", errStoredCopyRefused, seq, subject, err)
	}
	stored.Time = cfg.takeoverFaults.frameStoredAt(subject, seq, stored.Time)
	return held, stored, nil
}

func sequenceGone(ctx context.Context, client *bus.Client, seq uint64) bool {
	stream, err := client.StreamID(ctx)
	return err == nil && client.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{StreamID: stream},
		[]bus.SequenceTarget{{Sequence: seq}})[0].Presence == bus.SequenceAbsent
}

func sameKeptMessage(item contracts.Envelope, keep bus.Keep, held contracts.Envelope) bool {
	return sameSend(item, held) && sameKeptSender(item, keep, held)
}

func sameKeptSender(item contracts.Envelope, keep bus.Keep, held contracts.Envelope) bool {
	_, toRole := roleframe.RoleOfTopic(item.Topic)
	_, heldToRole := roleframe.RoleOfTopic(held.Topic)
	return (item.Topic == held.Topic || toRole && heldToRole) &&
		(item.SourceSession == held.SourceSession || held.SourceSession == "" && provenDaemons(item, keep))
}

func sameKeptEvent(item contracts.Envelope, keep bus.Keep, held contracts.Envelope) bool {
	return item.EventID != "" && item.EventID == held.EventID && item.Source == held.Source &&
		item.SourceEventID == held.SourceEventID && sameKeptSender(item, keep, held)
}

func provenDaemons(item contracts.Envelope, keep bus.Keep) bool {
	_, daemon := daemonReports(item, keep)
	return daemon && contracts.IsLegionDaemonKey(item.DedupeKey)
}

var errKeptKeyConflict = errors.New("the key belongs to another message")

func forwardKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, handed roleForward, forward contracts.Envelope) (contracts.Envelope, uint64, bool, error) {
	subject := contracts.LegacyAgentSubject(handed.sessionID)
	keep := stored.Keep
	keep.Keyed, keep.Attempt, keep.Since = false, 0, keptCopyStart(stored)
	keep.OriginDropped = originDropReport(cfg, originCopyDrain, keep.Origin)
	send := func(item contracts.Envelope, msgID string) (bus.StoredAck, error) {
		keep.Receipt = keptCopyReceipt(role, msgID, stored, handed.item)
		return cfg.forwardAndWait(ctx, subject, item, msgID, roleForwardBound(), keep)
	}
	hostDedupes := bus.KeyNamesTheMessage(handed.item)
	marked := keptUnderCallersKey(stored, handed.item)
	var msgID string
	if marked {
		msgID = bus.KeyedMsgID(forward, subject)
	} else {
		msgID = handed.msgID(subject)
	}
	byKey := marked || hostDedupes
	ack, err := send(forward, msgID)
	if marked && errors.Is(err, bus.ErrTooLarge) {
		forward.DedupeKey = contracts.RoleForwardDedupeKey(handed.item, handed.sessionID)
		byKey = hostDedupes
		if actual := handed.msgID(subject); actual != msgID {
			msgID = actual
			ack, err = send(forward, msgID)
		}
	}
	if err == nil && ack.Duplicate && byKey && !publisherNamesMessage(handed.item) {
		taken, readErr := keyTakenByAnother(ctx, cfg, role, handed.sessionID, keep, forward, ack.Sequence)
		if errors.Is(readErr, errStoredCopyRefused) {
			taken, readErr = hostDedupes && !errors.Is(readErr, errStoredCopyOtherKey), nil
		}
		switch {
		case readErr != nil:
			return contracts.Envelope{}, 0, true, readErr
		case taken && hostDedupes:
			return contracts.Envelope{}, 0, true, errKeptKeyConflict
		case taken:
			msgID = bus.ForwardMsgID(handed.item.EventID, subject)
			ack, err = send(forward, msgID)
		}
	}
	if err != nil || !ack.Duplicate {
		return forward, ack.Sequence, false, err
	}
	held, sequence, err := forwardPastLateFrame(ctx, cfg, role, handed.sessionID, keep, forward, msgID, ack.Sequence)
	return held, sequence, true, err
}

func readForwardedFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, holder string, forward contracts.Envelope, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	subject := contracts.LegacyAgentSubject(holder)
	frame, stored, err := readStoredFrame(ctx, cfg.client, cfg.takeoverFaults, subject, forward, seq)
	if errors.Is(err, nats.ErrMsgNotFound) && !sequenceGone(ctx, cfg.client, seq) {
		err = fmt.Errorf("%w: %w", &bus.UnreadableSubjectError{Stream: bus.Stream, Subject: subject}, err)
	}
	return frame, stored, err
}

func keyTakenByAnother(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, keep bus.Keep, forward contracts.Envelope, seq uint64) (bool, error) {
	held, stored, err := readForwardedFrame(ctx, cfg, holder, forward, seq)
	if err != nil {
		return false, err
	}
	if !sameKeptMessage(forward, keep, held) && !sameKeptEvent(forward, keep, held) {
		return true, nil
	}
	heldRole := frameRole(held, role)
	if heldRole == role {
		return false, nil
	}
	return lateFrameWithdrawn(ctx, cfg, held, stored, heldRole)
}

func forwardPastLateFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, walked bus.Keep, forward contracts.Envelope, msgID string, seq uint64) (contracts.Envelope, uint64, error) {
	subject := contracts.LegacyAgentSubject(holder)
	for {
		frame, stored, err := readForwardedFrame(ctx, cfg, holder, forward, seq)
		if errors.Is(err, errStoredCopyRefused) {
			msgID = withdrawnForwardMsgID(msgID, seq)
			ack, err := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), walked)
			if err != nil || !ack.Duplicate {
				return forward, ack.Sequence, err
			}
			seq = ack.Sequence
			continue
		}
		if err != nil {
			return contracts.Envelope{}, 0, err
		}
		if dispatchWrote(frame, stored) {
			entry, err := bucketSessionEntry(ctx, cfg.clk(), cfg.sessions, holder, listenerClaimReadTimeout)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				return contracts.Envelope{}, 0, fmt.Errorf("read where session %s began to read: %w", holder, err)
			}
			if err == nil && entry.ConsumerHoldsStored(stored.Sequence) {
				return frame, seq, nil
			}
		}
		withdrawn, err := lateFrameWithdrawn(ctx, cfg, frame, stored, role)
		if err != nil || !withdrawn {
			return frame, seq, err
		}
		frame.HolderEpoch = forward.HolderEpoch
		frame, walked = sentAgain(frame, keepPastWithdrawn(cfg, originCopyDrain, walked, stored), cfg.now())
		forward, msgID = frame, withdrawnForwardMsgID(msgID, seq)
		ack, err := cfg.forwardAndWait(ctx, subject, forward, msgID, roleForwardBound(), walked)
		if err != nil || !ack.Duplicate {
			return forward, ack.Sequence, err
		}
		seq = ack.Sequence
	}
}
