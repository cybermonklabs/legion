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
	return holderHoldsCopy(ctx, cfg, role, holder, forward, kept.Keep, forwards)
}

// holderHoldsCopy reports whether the holder still holds a copy of forward, the message under its key, at a sequence
// that the delivery ledger's forwards record for the pair: a copy that went out under that key, that is the same
// message, and that was not withdrawn.
func holderHoldsCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, forward contracts.Envelope, keep bus.Keep, forwards []dedupe.Forward) (bool, error) {
	senders := []string{forward.SourceSession}
	if provenDaemons(forward, keep) {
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
		under, err := heldUnderKey(ctx, cfg, role, holder, forward, held, stored)
		if err != nil {
			return false, err
		}
		if !under || !sameKeptMessage(forward, keep, held) {
			continue
		}
		if withdrawn, err := lateFrameWithdrawn(ctx, cfg, held, stored, roleframe.RoleOf(held)); err != nil || !withdrawn {
			return err == nil, err
		}
	}
	return false, nil
}

// heldUnderKey reports whether held, a copy stored on the holder's subject, went out under item's key: a forward under
// the caller's key or the role's, or the hand-over's forward of a takeover's copy of the message that first went out
// under it (takenRootKey).
func heldUnderKey(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, item, held contracts.Envelope, stored bus.StoredMessage) (bool, error) {
	if held.DedupeKey == callersForwardKey(item) || held.DedupeKey == contracts.RoleForwardDedupeKey(item, holder) {
		return true, nil
	}
	root, err := takenRootKey(ctx, cfg, role, held, stored.Keep)
	return err == nil && root != "" && root == item.DedupeKey, err
}

// keptOriginal is the delivery ledger's attempt at the pair of the holder and the key that the message of a takeover's
// kept copy first went out under. A send under that key can reach the holder before the hand-over forwards the copy,
// or after it, and either way the holder must hold one copy of the message. The drain holds a Proceed attempt until
// its forward settles, so a send under the key waits for it.
type keptOriginal struct {
	item    contracts.Envelope
	attempt dedupe.Attempt
	asked   bool
	busy    bool
}

// took asks the ledger for the pair of the holder and the key that the message of the takeover's copy stored first
// went out under, and reports whether the holder holds a copy of it under that key that reached it after the frame
// that the takeover copied. It asks nothing for any other copy.
//
// A copy from before that frame does not count. The message went on after it: a copy that a holder got before it
// lost the role does not stop the copy of the next holder's unread frame when the role comes back to it. The frame
// itself does not count either: a takeover's copy of a frame stored late on the holder's own subject (lateFrameWithdrawn)
// is how the holder gets the message again, since its reader may have started past that frame. A key that names the
// message is no exception: the ledger records no copy for it, so the check finds none and the hand-over forwards.
func (o *keptOriginal) took(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, holder string, stored bus.StoredMessage) (bool, error) {
	taken, err := bus.ReadKeptCopy(stored, role)
	if err != nil {
		return false, nil
	}
	key, frame, ok := bus.KeptFrameOriginal(stored, taken, role)
	if !ok || key == "" || key == taken.DedupeKey {
		return false, nil
	}
	original := taken
	original.DedupeKey = key
	attempt, err := cfg.ledger.Attempt(bus.MsgIDKey(original).String(), holder)
	if err != nil {
		cfg.logger.Warn(ledgerUnavailableLine,
			slog.String("operation", "attempt"),
			slog.String("role", role),
			slog.String("session_id", holder),
			slog.String("event_id", original.EventID),
			slog.String("dedupe_key", original.DedupeKey),
			slog.String("error", err.Error()))
		return false, nil
	}
	o.item, o.attempt, o.asked = original, attempt, true
	switch attempt.Verdict {
	case dedupe.InFlight, dedupe.Deferred:
		o.busy = true
	case dedupe.Delivered:
		return holderHoldsCopy(ctx, cfg, role, holder, original, stored.Keep, forwardsAfter(attempt.Forwards, frame))
	}
	return false, nil
}

// forwardsAfter is the forwards stored after sequence seq.
func forwardsAfter(forwards []dedupe.Forward, seq uint64) []dedupe.Forward {
	var after []dedupe.Forward
	for _, forward := range forwards {
		if forward.Sequence > seq {
			after = append(after, forward)
		}
	}
	return after
}

// clear gives up an attempt that took proceeds with, where the drain forwards nothing.
func (o *keptOriginal) clear(cfg listenerDeliveryHandlerConfig) {
	if o.asked {
		clearLedgerAttempt(cfg, o.item, o.attempt)
	}
}

// record writes the drain's forward of the takeover's copy into the pair's delivered record, with the copy's sequence
// on the holder's subject, so that a later send under the key finds the copy the holder holds.
func (o *keptOriginal) record(cfg listenerDeliveryHandlerConfig, holder string, held contracts.Envelope, sequence uint64) {
	if !o.asked {
		return
	}
	var forwards []dedupe.Forward
	if sequence != 0 {
		forwards = []dedupe.Forward{{Digest: forwardDigest(holder, held.SourceSession, o.item.DedupeKey, held), Holder: holder, Sequence: sequence}}
	}
	recordForwarded(cfg, holder, o.item, o.attempt, forwards)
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
	// The forward of a takeover's copy points at the copy, so that a takeover of the forward can name the key that the
	// message first went out under (takenRootKey).
	if _, _, taken := bus.KeptFrameOriginal(stored, handed.item, role); taken {
		kept.From = stored.Sequence
	}
	named := publisherNamesMessage(handed.item)
	byCallersKey := keptUnderCallersKey(stored, handed.item)
	first := keptFirstMsgID(stored, handed, forward)
	sent, keep, msgID, recovered, duplicate := forward, kept, handed.storedAs(stored.Keep, forward, first), false, false
	for {
		if !recovered {
			keep.Receipt = keptCopyReceipt(role, msgID, stored, handed.item)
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
