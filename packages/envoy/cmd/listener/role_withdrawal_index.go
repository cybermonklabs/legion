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

// withdrawalFact describes a decision about one original stored frame, not about a pending
// request that happened to meet it as a duplicate. LegacyMark is metadata provenance only; its
// distinct message id cannot compete with a steady-state mark or takeover copy.
type withdrawalFact struct {
	Kind          string    `json:"kind"`
	Role          string    `json:"role"`
	FrameSequence uint64    `json:"frame_sequence"`
	DedupeKey     string    `json:"dedupe_key"`
	EventID       string    `json:"event_id"`
	StoredAt      time.Time `json:"stored_at"`
	LegacyMark    uint64    `json:"legacy_mark,omitempty"`
}

func withdrawalIndexSubject(role string, seq uint64) (string, error) {
	if !roles.ValidClaimKey(role) || seq == 0 {
		return "", fmt.Errorf("invalid withdrawal identity: role %q, frame sequence %d", role, seq)
	}
	return withdrawalIndexPrefix + role + "." + strconv.FormatUint(seq, 10), nil
}

func withdrawalFactOf(frame contracts.Envelope, role string, seq uint64, storedAt time.Time) (withdrawalFact, error) {
	if _, err := withdrawalIndexSubject(role, seq); err != nil {
		return withdrawalFact{}, err
	}
	if frameRole(frame, "") != role || frame.DedupeKey == "" || frame.EventID == "" || storedAt.IsZero() || frame.KeptAt != nil {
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

func decodeWithdrawalFact(stored bus.StoredMessage, frame contracts.Envelope, role string, seq uint64, storedAt time.Time) (withdrawalFact, error) {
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
	subject, err := withdrawalIndexSubject(role, seq)
	if err != nil {
		return fact, err
	}
	if stored.Subject != subject || stored.Sequence == 0 || stored.Time.IsZero() ||
		fact.Kind != "withdrawn" || fact.Role != role || fact.FrameSequence != seq ||
		fact.DedupeKey != frame.DedupeKey || fact.EventID == "" || fact.EventID != frame.EventID ||
		!fact.StoredAt.Equal(storedAt) || storedAt.IsZero() || frameRole(frame, "") != role || frame.KeptAt != nil ||
		stored.MsgID != withdrawalFactMsgID(fact) ||
		(fact.LegacyMark != 0 && (fact.LegacyMark <= seq || fact.LegacyMark >= stored.Sequence)) {
		return fact, fmt.Errorf("withdrawal fact at %d contradicts role %s's original frame %d", stored.Sequence, role, seq)
	}
	return fact, nil
}

// promptFrameWithdrawn reads only prompt, unkept frames. Existing late-frame arbitration owns
// late frames and their legacy subject; a kept forward cannot acquire a prompt withdrawal.
// An absence is never cached. Every error is unsettled, including a contradictory present fact.
func promptFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, seq uint64, storedAt time.Time, requestedRole string) (bool, error) {
	if frame.KeptAt != nil || frameStoredLate(frame, storedAt) {
		return false, nil
	}
	role := frameRole(frame, "")
	if role == "" {
		return false, nil
	}
	subject, err := withdrawalIndexSubject(role, seq)
	if err != nil {
		return false, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	if fail := cfg.takeoverFaults.faults().withdrawalRead; fail != nil {
		if err := fail(role, seq); err != nil {
			return false, fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, roleForwardTimeout)
	defer cancel()
	stored, found, err := cfg.client.ExactStoredMessage(readCtx, subject)
	if err != nil {
		return false, fmt.Errorf("%w: read %s: %v", errLateFrameUnsettled, subject, err)
	}
	if !found {
		return false, nil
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
	if frame.KeptAt == nil && frameStoredLate(frame, storedAt) {
		return lateFrameWithdrawn(ctx, cfg, frame, seq, storedAt, role)
	}
	return promptFrameWithdrawn(ctx, cfg, frame, seq, storedAt, role)
}

func acceptPromptRoleFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, seq uint64, storedAt time.Time, role string) error {
	withdrawn, err := promptFrameWithdrawn(ctx, cfg, frame, seq, storedAt, role)
	if err != nil {
		return err
	}
	if withdrawn {
		return fmt.Errorf("%w: frame %d was withdrawn, not delivered", errLateFrameUnsettled, seq)
	}
	return nil
}

// takenRoleFrameOutcome interprets the exact record a copy's duplicate acknowledgement names.
// A prompt index fact is not a copied envelope. Even a successful arbitration cannot confirm a
// replacement: callers keep the original consumer floor or takeover cursor pending.
func takenRoleFrameOutcome(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, frame contracts.Envelope, seq uint64, at time.Time, ack bus.StoredAck) error {
	if !ack.Duplicate {
		return nil
	}
	stored, err := readStoredAt(ctx, cfg.client, bus.KeptTopicPrefix+">", ack.Sequence)
	if err != nil {
		return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	if strings.HasPrefix(stored.Subject, withdrawalIndexPrefix) {
		if at.IsZero() {
			original, err := readStoredAt(ctx, cfg.client, contracts.AgentTopicPrefix+">", seq)
			if err != nil {
				return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
			}
			raw, err := readRoleFrame(original.Data)
			if err != nil {
				return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
			}
			frame, at = raw.envelope(), original.Time
		}
		if _, err := decodeWithdrawalFact(stored, frame, role, seq, at); err != nil {
			return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
		}
		return fmt.Errorf("%w: withdrawal of frame %d won arbitration, not replacement delivery", errLateFrameUnsettled, seq)
	}
	if stored.Subject != bus.KeptRoleSubject(role) {
		return fmt.Errorf("%w: arbitration names another subject", errLateFrameUnsettled)
	}
	// Preserve legacy mark interpretation. Index records never enter this decoder.
	return nil
}

// acknowledgedRoleForward classifies the stored original a held forward actually met, never
// the pending envelope. Recovery reuses the kept walk's forward-past chain and original identity.
func acknowledgedRoleForward(ctx context.Context, cfg listenerDeliveryHandlerConfig, forward roleForward, ack bus.StoredAck) error {
	if !ack.Duplicate {
		return nil
	}
	subject := contracts.LegacyAgentSubject(forward.sessionID)
	return forwardPastLateFrame(ctx, cfg, frameRole(forward.item, ""), subject, forward.forwarded(), forward.msgID(subject), ack.Sequence)
}

// settleRoleStoredCopy is the HTTP path's recovery of a confirmed withdrawn original. It checks
// the current claim before starting a replacement and keeps the original event/key/role. A
// successful metadata arbitration is never substituted for this replacement acknowledgement.
func settleRoleStoredCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, seq uint64, at time.Time, role, originalSubject, recipient string) error {
	withdrawn, err := roleFrameWithdrawn(ctx, cfg, frame, seq, at, role)
	if err != nil || !withdrawn {
		return err
	}
	holder, err := readRoleClaimHolder(ctx, cfg, role)
	if err != nil || holder == "" || holder != recipient {
		return fmt.Errorf("%w: the role's current holder did not confirm the replacement target: %v", errLateFrameUnsettled, err)
	}
	subject := contracts.LegacyAgentSubject(recipient)
	msgID := bus.ForwardMsgID(frame.DedupeKey, subject)
	if subject == originalSubject {
		msgID = withdrawnForwardMsgID(msgID, seq)
	}
	ack, err := cfg.forwardAndWait(subject, frame, msgID, roleForwardBound())
	if err != nil {
		return fmt.Errorf("%w: replacement forward: %v", errLateFrameUnsettled, err)
	}
	if ack.Duplicate {
		return forwardPastLateFrame(ctx, cfg, role, subject, frame, msgID, ack.Sequence)
	}
	return nil
}
