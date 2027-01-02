package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/dedupe"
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

func forwardRecord(holder string, item, forward contracts.Envelope, sequence uint64) []dedupe.Forward {
	if sequence == 0 || publisherNamesMessage(item) {
		return nil
	}
	return []dedupe.Forward{{Digest: forwardDigest(holder, forward.SourceSession, item.DedupeKey, forward), Holder: holder, Sequence: sequence}}
}

func (f roleForward) intent() []dedupe.Forward {
	return f.intentOf(f.forwarded(), f.msgID(contracts.LegacyAgentSubject(f.sessionID)))
}

func (f roleForward) intentOf(sent contracts.Envelope, msgID string) []dedupe.Forward {
	if publisherNamesMessage(f.item) {
		return nil
	}
	return []dedupe.Forward{{Digest: forwardDigest(f.sessionID, f.item.SourceSession, sent.DedupeKey, sent), Holder: f.sessionID, MsgID: msgID}}
}

func keptIntent(stored bus.StoredMessage, role, holder string) []dedupe.Forward {
	item, err := bus.ReadKeptCopy(stored, role)
	if err != nil {
		return nil
	}
	handed := roleForward{item: item, sessionID: holder}
	forward := handed.forwarded()
	forward.DedupeKey = keptForwardKey(stored, item, holder)
	return handed.intentOf(forward, keptFirstMsgID(stored, handed, forward))
}

func keptFirstMsgID(stored bus.StoredMessage, handed roleForward, forward contracts.Envelope) string {
	subject := contracts.LegacyAgentSubject(handed.sessionID)
	if keptUnderCallersKey(stored, handed.item) {
		return bus.KeyedMsgID(forward, subject)
	}
	return handed.msgID(subject)
}

func (f roleForward) storedAs(keep bus.Keep, sent contracts.Envelope, msgID string) string {
	senders := []string{f.item.SourceSession}
	if provenDaemons(f.item, keep) {
		senders = append(senders, "")
	}
	for _, doubt := range f.attempt.InDoubt {
		for _, sender := range senders {
			if doubt.Holder == f.sessionID && doubt.MsgID != "" && doubt.Digest == forwardDigest(f.sessionID, sender, sent.DedupeKey, sent) {
				return doubt.MsgID
			}
		}
	}
	return msgID
}

func recordForwarded(cfg listenerDeliveryHandlerConfig, holder string, item contracts.Envelope, attempt dedupe.Attempt, recorded []dedupe.Forward) {
	if attempt.Verdict == dedupe.Proceed {
		recordLedgerAttempt(cfg, item, holder, attempt, recorded...)
		return
	}
	for _, forward := range recorded {
		if err := cfg.ledger.RecordForward(bus.MsgIDKey(item).String(), holder, forward); err != nil {
			cfg.logger.Warn(ledgerUnavailableLine,
				slog.String("operation", "record_forward"),
				slog.String("session_id", holder),
				slog.String("event_id", item.EventID),
				slog.Uint64("sequence", forward.Sequence),
				slog.String("error", err.Error()))
		}
	}
}

func recordedForward(forwards []dedupe.Forward, digest string) (string, uint64, bool) {
	for _, recorded := range forwards {
		if recorded.Digest == digest {
			return recorded.Holder, recorded.Sequence, true
		}
	}
	return "", 0, false
}

func holderTook(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, kept bus.StoredMessage, forwards []dedupe.Forward) (bool, error) {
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
		recordedHolder, seq, recorded := recordedForward(forwards, forwardDigest(holder, sender, forward.DedupeKey, forward))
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
		if withdrawn, err := lateFrameWithdrawn(ctx, cfg, held, stored, roleframe.RoleOf(held)); err != nil || !withdrawn {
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
	held, err := decodeStoredFrame(stored, subject, seq)
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, err
	}
	stored.Time = cfg.takeoverFaults.frameStoredAt(subject, seq, stored.Time)
	return held, stored, refuseForgedCopy(cfg, stored)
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
		(item.SourceSession == held.SourceSession || provenDaemons(item, keep) && namesNoOtherSender(held, item.SourceSession))
}

func namesNoOtherSender(held contracts.Envelope, session string) bool {
	return held.SourceSession == "" && (held.Sender == nil || held.Sender.SessionID == "" || held.Sender.SessionID == session)
}

func sameKeptEvent(item contracts.Envelope, keep bus.Keep, held contracts.Envelope) bool {
	return item.EventID != "" && item.EventID == held.EventID && item.Source == held.Source &&
		item.SourceEventID == held.SourceEventID && sameKeptSender(item, keep, held)
}

func provenDaemons(item contracts.Envelope, keep bus.Keep) bool {
	_, daemon := daemonReports(item, keep)
	return daemon && contracts.IsLegionDaemonKey(item.DedupeKey)
}

const otherCopyMark = ":past-other:"

func pastOtherMsgID(first string, seq uint64) string {
	return first + otherCopyMark + strconv.FormatUint(seq, 10)
}

var errKeptKeyConflict = errors.New("the key belongs to another message")

var errForwardedCopyGone = fmt.Errorf("%w: it left the stream", errStoredCopyRefused)

func forwardKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, stored bus.StoredMessage, handed roleForward, forward contracts.Envelope) (contracts.Envelope, uint64, bool, error) {
	subject := contracts.LegacyAgentSubject(handed.sessionID)
	kept := stored.Keep
	kept.Keyed, kept.Since = false, bus.KeptCopyStart(stored)
	kept.OriginDropped = originDropReport(cfg, originCopyDrain, kept.Origin)
	named := publisherNamesMessage(handed.item)
	byCallersKey := keptUnderCallersKey(stored, handed.item)
	first := keptFirstMsgID(stored, handed, forward)
	sent, keep, msgID, recovered, duplicate := forward, kept, handed.storedAs(stored.Keep, forward, first), false, false
	var notice *bus.KeptAnswerForward
	if stored.Sequence != 0 && bus.IsKeptAnswer(handed.item) {
		attempt, _, _ := bus.ValidatedKeptAttempt(stored, handed.item, role)
		key := stored.Keep.Key
		if key == "" {
			key = handed.item.DedupeKey
		}
		notice = &bus.KeptAnswerForward{
			Role: role, Session: handed.sessionID, SourceEventID: handed.item.SourceEventID,
			EnvelopeID: handed.item.EventID, DedupeKey: key, KeptSequence: stored.Sequence, KeepAttempt: attempt,
		}
	}
	for {
		if !recovered {
			keep.Receipt = keptCopyReceipt(role, msgID, stored, handed.item)
		}
		if notice != nil {
			notice.ForwardKey = sent.DedupeKey
			if err := cfg.client.PublishKeptAnswerForward(ctx, *notice, msgID); err != nil {
				return contracts.Envelope{}, 0, duplicate, fmt.Errorf("record the intended forward of %s to %s: %w", sent.EventID, handed.sessionID, err)
			}
		}
		ack, err := cfg.forwardAndWait(ctx, subject, sent, msgID, roleForwardBound(), keep)
		if byCallersKey && errors.Is(err, bus.ErrTooLarge) {
			byCallersKey = false
			sent.DedupeKey = contracts.RoleForwardDedupeKey(handed.item, handed.sessionID)
			if actual := handed.msgID(subject); actual != msgID {
				first, msgID = actual, actual
				continue
			}
		}
		if err != nil || !ack.Duplicate {
			return sent, ack.Sequence, duplicate, err
		}
		held, copied, err := readForwardedFrame(ctx, cfg, handed.sessionID, sent, ack.Sequence)
		refused := errors.Is(err, errStoredCopyRefused)
		if err != nil && !refused {
			return contracts.Envelope{}, 0, true, err
		}
		ours := !refused && (named || sameKeptMessage(forward, kept, held) || sameKeptEvent(forward, kept, held))
		if ours {
			duplicate = true
			stands, err := keptCopyStands(ctx, cfg, role, handed.sessionID, held, copied, named)
			if err != nil || stands {
				return held, ack.Sequence, true, err
			}
			if roleframe.RoleOf(held) == role {
				held.HolderEpoch = forward.HolderEpoch
				sent, keep = sentAgain(held, keepPastWithdrawn(cfg, originCopyDrain, keep, copied), cfg.now())
				recovered, msgID = true, withdrawnForwardMsgID(msgID, ack.Sequence)
				continue
			}
		}
		foreign := errors.Is(err, errStoredCopyOtherKey) ||
			refused && cfg.client.SourceCheckEnabled() && !errors.Is(err, errForwardedCopyGone)
		if bus.KeyNamesTheMessage(handed.item) && !named && !foreign {
			return contracts.Envelope{}, 0, true, errKeptKeyConflict
		}
		msgID = pastOtherMsgID(first, ack.Sequence)
	}
}

func keptCopyStands(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, held contracts.Envelope, copied bus.StoredMessage, named bool) (bool, error) {
	if dispatchWrote(held, copied) {
		entry, err := bucketSessionEntry(ctx, cfg.clk(), cfg.sessions, holder, listenerClaimReadTimeout)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return false, fmt.Errorf("read where session %s began to read: %w", holder, err)
		}
		if err == nil && entry.ConsumerHoldsStored(copied.Sequence) {
			return true, nil
		}
	}
	if !named {
		role = roleframe.RoleOf(held)
	}
	withdrawn, err := lateFrameWithdrawn(ctx, cfg, held, copied, role)
	return !withdrawn, err
}

func readForwardedFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, holder string, forward contracts.Envelope, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	subject := contracts.LegacyAgentSubject(holder)
	frame, stored, err := readStoredFrame(ctx, cfg.client, cfg, subject, forward, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		if !sequenceGone(ctx, cfg.client, seq) {
			return frame, stored, fmt.Errorf("%w: %v", &bus.UnreadableSubjectError{Stream: bus.Stream, Subject: subject}, err)
		}
		err = fmt.Errorf("%w: sequence %d of %s", errForwardedCopyGone, seq, subject)
	}
	return frame, stored, err
}

func refuseForgedCopy(cfg listenerDeliveryHandlerConfig, stored bus.StoredMessage) error {
	if judged := judgeSource(cfg, stored.Subject, stored.Keep.Origin, stored.Data); judged.reason != "" {
		return fmt.Errorf("%w: sequence %d of %s: %s", errStoredCopyRefused, stored.Sequence, stored.Subject, judged.reason)
	}
	return nil
}
