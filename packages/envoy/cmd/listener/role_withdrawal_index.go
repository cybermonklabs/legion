package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
)

const withdrawalIndexPrefix = bus.KeptTopicPrefix + "withdrawn."

type withdrawalFact struct {
	Kind          string    `json:"kind"`
	Role          string    `json:"role"`
	FrameSequence uint64    `json:"frame_sequence"`
	DedupeKey     string    `json:"dedupe_key"`
	EventID       string    `json:"event_id"`
	StoredAt      time.Time `json:"stored_at"`
	LegacyMark    uint64    `json:"legacy_mark,omitempty"`
}

// roleStoredFrame retains the receipt beside the envelope it identifies. In particular, a
// replacement withdrawn in turn extends its actual message-id chain, not a reconstructed root.
type roleStoredFrame struct {
	frame  contracts.Envelope
	stored bus.StoredMessage
}

func withdrawalIndexSubject(role string, seq uint64) (string, error) {
	if !roles.ValidClaimKey(role) || seq == 0 {
		return "", fmt.Errorf("invalid withdrawal identity: role %q, frame sequence %d", role, seq)
	}
	return withdrawalIndexPrefix + role + "." + strconv.FormatUint(seq, 10), nil
}

// storedFrameRole adds the explicit role mark only for stored-frame readers. frameRole's
// topic-only fallback contract remains unchanged for its other callers.
func storedFrameRole(frame contracts.Envelope, fallback string) string {
	if role := frameRole(frame, ""); role != "" {
		return role
	}
	if role, ok := roleOfLaneTopic(contracts.RoleTopicPrefix + frame.Role); ok {
		return role
	}
	return fallback
}

func withdrawalFactOf(frame contracts.Envelope, role string, seq uint64, storedAt time.Time) (withdrawalFact, error) {
	if _, err := withdrawalIndexSubject(role, seq); err != nil {
		return withdrawalFact{}, err
	}
	if storedFrameRole(frame, "") != role || frame.DedupeKey == "" || frame.EventID == "" || storedAt.IsZero() || frame.KeptAt != nil {
		return withdrawalFact{}, fmt.Errorf("frame %d has no complete unkept role identity", seq)
	}
	return withdrawalFact{Kind: "withdrawn", Role: role, FrameSequence: seq, DedupeKey: frame.DedupeKey, EventID: frame.EventID, StoredAt: storedAt.UTC()}, nil
}

func withdrawalFactMsgID(fact withdrawalFact) string {
	key := strings.TrimPrefix(fact.DedupeKey, contracts.RoleForwardDedupePrefix)
	arbitration := takenFrameMsgID(key, fact.Role, fact.FrameSequence)
	if fact.LegacyMark != 0 {
		return "withdrawal-index:legacy:" + strconv.FormatUint(fact.LegacyMark, 10) + ":" + arbitration
	}
	return arbitration
}

// decodeWithdrawalRecord validates everything that remains observable even after an original
// has authoritatively expired. Absence never excuses an invalid retained fact.
func decodeWithdrawalRecord(stored bus.StoredMessage) (withdrawalFact, error) {
	var fact withdrawalFact
	if err := json.Unmarshal(stored.Data, &fact); err != nil {
		return fact, fmt.Errorf("decode withdrawal fact: %w", err)
	}
	var fields uint8
	var fieldErr error
	if err := eachTopLevelField(stored.Data, func(key, _ []byte) {
		var bit uint8
		switch jsonKey(key) {
		case "kind":
			bit = 1
		case "role":
			bit = 2
		case "frame_sequence":
			bit = 4
		case "dedupe_key":
			bit = 8
		case "event_id":
			bit = 16
		case "stored_at":
			bit = 32
		case "legacy_mark":
			bit = 64
		default:
			fieldErr = fmt.Errorf("withdrawal fact has an unknown field")
		}
		if bit != 0 && fields&bit != 0 {
			fieldErr = fmt.Errorf("withdrawal fact repeats an identity field")
		}
		fields |= bit
	}); err != nil {
		return fact, err
	}
	if fieldErr != nil {
		return fact, fieldErr
	}
	if fields&63 != 63 {
		return fact, fmt.Errorf("withdrawal fact has an incomplete identity")
	}
	subject, err := withdrawalIndexSubject(fact.Role, fact.FrameSequence)
	if err != nil {
		return fact, err
	}
	if stored.Subject != subject || stored.Sequence <= fact.FrameSequence || stored.Time.IsZero() || fact.Kind != "withdrawn" || fact.DedupeKey == "" || fact.EventID == "" || fact.StoredAt.IsZero() || stored.MsgID != withdrawalFactMsgID(fact) || (fact.LegacyMark != 0 && (fact.LegacyMark <= fact.FrameSequence || fact.LegacyMark >= stored.Sequence)) {
		return fact, fmt.Errorf("withdrawal fact at %d has a contradictory stored identity", stored.Sequence)
	}
	return fact, nil
}

func decodeWithdrawalFact(stored bus.StoredMessage, frame contracts.Envelope, role string, seq uint64, storedAt time.Time) (withdrawalFact, error) {
	fact, err := decodeWithdrawalRecord(stored)
	if err != nil {
		return fact, err
	}
	if fact.Role != role || fact.FrameSequence != seq || fact.DedupeKey != frame.DedupeKey || fact.EventID != frame.EventID || !fact.StoredAt.Equal(storedAt) || storedAt.IsZero() || storedFrameRole(frame, "") != role || frame.KeptAt != nil {
		return fact, fmt.Errorf("withdrawal fact at %d contradicts role %s's original frame %d", stored.Sequence, role, seq)
	}
	return fact, nil
}

func readPromptWithdrawal(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, seq uint64) (bus.StoredMessage, bool, error) {
	subject, err := withdrawalIndexSubject(role, seq)
	if err != nil {
		return bus.StoredMessage{}, false, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	if fail := cfg.takeoverFaults.faults().withdrawalRead; fail != nil {
		if err := fail(role, seq); err != nil {
			return bus.StoredMessage{}, false, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, roleForwardTimeout)
	defer cancel()
	stored, found, err := cfg.client.ExactStoredMessage(readCtx, subject)
	if err != nil {
		return stored, false, fmt.Errorf("%w: read %s: %v", errLateFrameUnsettled, subject, err)
	}
	return stored, found, nil
}

// promptFrameWithdrawn is observational. Only an unstamped prompt original is eligible; the
// existing late-frame sites keep their legacy arbitration. No absence is cached or written.
func promptFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, seq uint64, storedAt time.Time, requestedRole string) (bool, error) {
	if frame.KeptAt != nil || frameStoredLate(frame, storedAt) {
		return false, nil
	}
	role := storedFrameRole(frame, "")
	if role == "" {
		return false, nil
	}
	stored, found, err := readPromptWithdrawal(ctx, cfg, role, seq)
	if err != nil || !found {
		return false, err
	}
	if _, err := decodeWithdrawalFact(stored, frame, role, seq, storedAt); err != nil {
		return false, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	if requestedRole != "" && role != requestedRole {
		return false, errLateFrameKeyConflict
	}
	return true, nil
}

func roleFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, seq uint64, storedAt time.Time, role string) (bool, error) {
	if frameStoredLate(frame, storedAt) {
		return lateFrameWithdrawn(ctx, cfg, frame, seq, storedAt, role)
	}
	return promptFrameWithdrawn(ctx, cfg, frame, seq, storedAt, role)
}

// promptRelayWithdrawal keeps the ordinary own-holder path on the scalar decoder. Only a
// present fact needs the field-by-field envelope read and its complete identity validation.
func promptRelayWithdrawal(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame roleFrame, stored bus.StoredMessage) (roleStoredFrame, bool, error) {
	if eligible := frame.eligibility(); eligible.KeptAt != nil || frameStoredLate(eligible, stored.Time) {
		return roleStoredFrame{}, false, nil
	}
	fact, found, err := readPromptWithdrawal(ctx, cfg, frame.role, stored.Sequence)
	if err != nil || !found {
		return roleStoredFrame{}, false, err
	}
	item := frame.envelope()
	if _, err := decodeWithdrawalFact(fact, item, frame.role, stored.Sequence, stored.Time); err != nil {
		return roleStoredFrame{}, false, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	return roleStoredFrame{frame: item, stored: stored}, true, nil
}

// recoveryMessage removes one routing prefix only when the record's agent subject, role and
// actual forward message id establish that provenance. It does not reinterpret a user key alone.
// A forward is named by its dedupe key - the publish route's, and a role-lane forward of a key that
// names its upstream event - or by its event id - a role-lane forward of any other key
// (roleForward.msgID) - and a forward past a withdrawn frame extends either root.
func recoveryMessage(original roleStoredFrame) contracts.Envelope {
	item := original.frame
	if !strings.HasPrefix(original.stored.Subject, contracts.AgentTopicPrefix) || storedFrameRole(item, "") == "" || !strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) {
		return item
	}
	for _, root := range [...]string{bus.ForwardMsgID(item.DedupeKey, original.stored.Subject), bus.ForwardMsgID(item.EventID, original.stored.Subject)} {
		if original.stored.MsgID == root || strings.HasPrefix(original.stored.MsgID, root+withdrawnFrameMark) {
			item.DedupeKey = strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
			return item
		}
	}
	return item
}

func validateRoleWinner(actual roleStoredFrame, expected contracts.Envelope, subject, msgID, role string) error {
	item := actual.frame
	logical := expected
	logical.DedupeKey = strings.TrimPrefix(expected.DedupeKey, contracts.RoleForwardDedupePrefix)
	winner := item
	winner.DedupeKey = logical.DedupeKey
	named := contracts.DedupeKeyNamesTheUpstreamEvent(logical)
	if actual.stored.Sequence == 0 || actual.stored.Subject != subject || actual.stored.MsgID != msgID || item.DedupeKey != expected.DedupeKey || storedFrameRole(item, "") != role || item.EventID == "" || item.Source != expected.Source || item.SourceSession != expected.SourceSession || contracts.DedupeKeyNamesTheUpstreamEvent(winner) != named || (!named && item.EventID != expected.EventID) || isWithdrawnFrame(item.DedupeKey, actual.stored.MsgID, role) {
		return fmt.Errorf("%w: acknowledged replacement at %d has another identity or is not a deliverable role copy", errLateFrameUnsettled, actual.stored.Sequence)
	}
	return nil
}

// recoverRoleStoredFrame is shared by HTTP, the relay, the kept walk and takeover arbitration.
// A validated fact starts it, but only the actual validated agent record ends recovery ownership.
func recoverRoleStoredFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, original roleStoredFrame, role, recipient string) (roleStoredFrame, error) {
	message := recoveryMessage(original)
	for {
		resolved, err := roles.ResolveHolder(ctx, leaderRoleClaims{cfg.registry}, leaderHolderSessions{cfg.sessions, cfg.clk()}, role)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: read the replacement holder: %v", errLateFrameUnsettled, err)
		}
		if resolved.State != roles.Live || resolved.Holder == "" {
			return roleStoredFrame{}, fmt.Errorf("%w: role %s has no eligible live replacement holder", errLateFrameUnsettled, role)
		}
		if recipient != "" && resolved.Holder != recipient {
			return roleStoredFrame{}, fmt.Errorf("%w: role %s now belongs to %s, not the replacement target %s", errLateFrameUnsettled, role, resolved.Holder, recipient)
		}
		forward := roleForward{item: message, sessionID: resolved.Holder}
		subject := contracts.LegacyAgentSubject(resolved.Holder)
		msgID := forward.msgID(subject)
		if original.stored.Subject == subject && original.stored.MsgID != "" {
			msgID = withdrawnForwardMsgID(original.stored.MsgID, original.stored.Sequence)
		}
		// Check after the blocking holder read and immediately before starting the forward: a
		// recovery starts no later than the role lane's hold bound after the message was issued,
		// with the kept-copy hour left for its recipient. Equality permits the final attempt.
		if pastHoldBound(time.UnixMilli(message.IssuedAt), cfg.now()) {
			return roleStoredFrame{}, fmt.Errorf("%w: the withdrawn message is past its recovery bound", errLateFrameUnsettled)
		}
		if err := ctx.Err(); err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: the recovery operation ended before its forward: %v", errLateFrameUnsettled, err)
		}
		ack, err := cfg.forwardAndWait(ctx, subject, forward.forwarded(), msgID, roleForwardBound(), holdBound{})
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: replacement forward: %v", errLateFrameUnsettled, err)
		}
		stored, err := readStoredAt(ctx, cfg.client, subject, ack.Sequence)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: replacement receipt: %v", errLateFrameUnsettled, err)
		}
		raw, err := readRoleFrame(stored.Data)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: replacement receipt: %v", errLateFrameUnsettled, err)
		}
		stored.Time = cfg.takeoverFaults.frameStoredAt(stored.Subject, stored.Sequence, stored.Time)
		actual := roleStoredFrame{frame: raw.envelope(), stored: stored}
		if err := validateRoleWinner(actual, forward.forwarded(), subject, msgID, role); err != nil {
			return roleStoredFrame{}, err
		}
		withdrawn, err := promptFrameWithdrawn(ctx, cfg, actual.frame, stored.Sequence, stored.Time, role)
		if err != nil || !withdrawn {
			return actual, err
		}
		original = actual
	}
}

// settleRoleStoredCopy is prompt-only at newly added hooks: it cannot add a legacy write on an
// empty-index path. The returned record is the actual canonical winner, possibly another envelope
// of the same named upstream event, never the pending HTTP request.
func settleRoleStoredCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, original roleStoredFrame, role, recipient string) (roleStoredFrame, bool, error) {
	withdrawn, err := promptFrameWithdrawn(ctx, cfg, original.frame, original.stored.Sequence, original.stored.Time, role)
	if err != nil || !withdrawn {
		return original, false, err
	}
	winner, err := recoverRoleStoredFrame(ctx, cfg, original, role, recipient)
	return winner, true, err
}

func takenRoleFrameOutcome(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, original roleStoredFrame, ack bus.StoredAck) error {
	if !ack.Duplicate {
		if ack.Sequence == 0 {
			return fmt.Errorf("%w: takeover acknowledgement names no sequence", errLateFrameUnsettled)
		}
		return nil
	}
	stored, err := readStoredAt(ctx, cfg.client, bus.KeptTopicPrefix+">", ack.Sequence)
	if err != nil {
		return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	seq := original.stored.Sequence
	if strings.HasPrefix(stored.Subject, withdrawalIndexPrefix) {
		if _, err := decodeWithdrawalFact(stored, original.frame, role, seq, original.stored.Time); err != nil {
			return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
		}
		_, err := recoverRoleStoredFrame(ctx, cfg, original, role, "")
		return err
	}
	key := frameForwardKey(original.frame.DedupeKey)
	copy, err := takenCopyRecord(stored, original, role)
	if err != nil {
		return err
	}
	if isWithdrawnFrame(copy.DedupeKey, stored.MsgID, role) {
		// Preserve the old late-frame mark's disposition only after validating its complete
		// identity and meaning. A prompt mark is the index record handled above.
		if frameStoredLate(original.frame, original.stored.Time) && copy.Payload == "" {
			return nil
		}
		return fmt.Errorf("%w: a legacy mark is not a prompt replacement", errLateFrameUnsettled)
	}
	if copy.DedupeKey != takenFrameDedupeKey(key, seq) {
		return fmt.Errorf("%w: arbitration receipt is not this original's copied envelope", errLateFrameUnsettled)
	}
	return nil
}

// takenCopyRecord decodes stored, the kept-lane record that answered original's arbitration id
// (takenFrameMsgID), and validates its identity: the role's kept lane, that exact id, the role, and
// original's event and sender. Its caller judges the record's meaning - original's copied envelope
// or a legacy mark - since a mark carries the same identity. Every mismatch, and a record that
// cannot be read, is unsettled (errLateFrameUnsettled).
func takenCopyRecord(stored bus.StoredMessage, original roleStoredFrame, role string) (contracts.Envelope, error) {
	raw, err := readRoleFrame(stored.Data)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	copy := raw.envelope()
	expectedID := takenFrameMsgID(frameForwardKey(original.frame.DedupeKey), role, original.stored.Sequence)
	if stored.Subject != bus.KeptRoleSubject(role) || stored.MsgID != expectedID || storedFrameRole(copy, "") != role || copy.EventID != original.frame.EventID || copy.Source != original.frame.Source || copy.SourceSession != original.frame.SourceSession {
		return contracts.Envelope{}, fmt.Errorf("%w: arbitration receipt has another role, event or message id", errLateFrameUnsettled)
	}
	return copy, nil
}
