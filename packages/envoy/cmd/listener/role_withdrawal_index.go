package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const withdrawalIndexPrefix = bus.KeptTopicPrefix + "withdrawn."

// withdrawalFactKind is the one meaning a withdrawal fact's kind may have.
const withdrawalFactKind = "withdrawn"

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

// storedFrameRole adds the explicit role mark only for stored-frame readers, read as readRoleFrame
// reads it (store.RoleClaimKeyOf). frameRole's topic-only fallback contract remains unchanged for
// its other callers.
func storedFrameRole(frame contracts.Envelope, fallback string) string {
	if role := frameRole(frame, ""); role != "" {
		return role
	}
	if frame.Role != "" {
		if role := store.RoleClaimKeyOf(frame.Role); role != "" {
			return role
		}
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
	return withdrawalFact{Kind: withdrawalFactKind, Role: role, FrameSequence: seq, DedupeKey: frame.DedupeKey, EventID: frame.EventID, StoredAt: storedAt.UTC()}, nil
}

func withdrawalFactMsgID(fact withdrawalFact) string {
	key := strings.TrimPrefix(fact.DedupeKey, contracts.RoleForwardDedupePrefix)
	arbitration := takenFrameMsgID(key, fact.Role, fact.FrameSequence)
	if fact.LegacyMark != 0 {
		return "withdrawal-index:legacy:" + strconv.FormatUint(fact.LegacyMark, 10) + ":" + arbitration
	}
	return arbitration
}

// The top-level fields a withdrawal fact may hold, one bit each; factRequired are the ones it
// must hold.
const (
	factKind uint8 = 1 << iota
	factRole
	factFrameSequence
	factDedupeKey
	factEventID
	factStoredAt
	factLegacyMark

	factRequired = factKind | factRole | factFrameSequence | factDedupeKey | factEventID | factStoredAt
)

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
			bit = factKind
		case "role":
			bit = factRole
		case "frame_sequence":
			bit = factFrameSequence
		case "dedupe_key":
			bit = factDedupeKey
		case "event_id":
			bit = factEventID
		case "stored_at":
			bit = factStoredAt
		case "legacy_mark":
			bit = factLegacyMark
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
	if fields&factRequired != factRequired {
		return fact, fmt.Errorf("withdrawal fact has an incomplete identity")
	}
	subject, err := withdrawalIndexSubject(fact.Role, fact.FrameSequence)
	if err != nil {
		return fact, err
	}
	if stored.Subject != subject || stored.Sequence <= fact.FrameSequence || stored.Time.IsZero() || fact.Kind != withdrawalFactKind || fact.DedupeKey == "" || fact.EventID == "" || fact.StoredAt.IsZero() || stored.MsgID != withdrawalFactMsgID(fact) || (fact.LegacyMark != 0 && (fact.LegacyMark <= fact.FrameSequence || fact.LegacyMark >= stored.Sequence)) {
		return fact, fmt.Errorf("withdrawal fact at %d has a contradictory stored identity", stored.Sequence)
	}
	return fact, nil
}

// decodeWithdrawalFact validates a stored fact against the one fact its original yields
// (withdrawalFactOf), so the encoder and this decoder share every identity rule.
func decodeWithdrawalFact(stored bus.StoredMessage, frame contracts.Envelope, role string, seq uint64, storedAt time.Time) (withdrawalFact, error) {
	fact, err := decodeWithdrawalRecord(stored)
	if err != nil {
		return fact, err
	}
	want, err := withdrawalFactOf(frame, role, seq, storedAt)
	if err != nil || fact.Role != want.Role || fact.FrameSequence != want.FrameSequence || fact.DedupeKey != want.DedupeKey || fact.EventID != want.EventID || !fact.StoredAt.Equal(want.StoredAt) {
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
	readCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleForwardTimeout)
	defer cancel()
	stored, found, err := cfg.client.ExactStoredMessage(readCtx, subject)
	if err != nil {
		return stored, false, fmt.Errorf("%w: read %s: %v", errLateFrameUnsettled, subject, err)
	}
	return stored, found, nil
}

// promptFrameWithdrawn is observational. Only an unstamped prompt original is eligible
// (promptIndexEligible); the existing late-frame sites keep their legacy arbitration. No absence
// is cached or written.
func promptFrameWithdrawn(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame contracts.Envelope, seq uint64, storedAt time.Time, requestedRole string) (bool, error) {
	if !promptIndexEligible(frame, storedAt) {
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

// promptRelayWithdrawal keeps the ordinary own-holder path on the scalar decoder. Only a
// present fact needs the field-by-field envelope read and its complete identity validation.
func promptRelayWithdrawal(ctx context.Context, cfg listenerDeliveryHandlerConfig, frame roleFrame, stored bus.StoredMessage) (roleStoredFrame, bool, error) {
	if !promptIndexEligible(frame.eligibility(), stored.Time) {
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
	for _, root := range [...]string{bus.ForwardMsgID(bus.MsgIDKey(item).String(), original.stored.Subject), bus.ForwardMsgID(item.EventID, original.stored.Subject)} {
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
	if actual.stored.Sequence == 0 || actual.stored.Subject != subject || actual.stored.MsgID != msgID || item.Topic == "" || item.DedupeKey != expected.DedupeKey || storedFrameRole(item, "") != role || item.EventID == "" || item.Source != expected.Source || item.SourceSession != expected.SourceSession || contracts.DedupeKeyNamesTheUpstreamEvent(winner) != named || (!named && item.EventID != expected.EventID) || isWithdrawnFrame(item.DedupeKey, actual.stored.MsgID, role) {
		return fmt.Errorf("%w: acknowledged replacement at %d has another identity or is not a deliverable role copy", errLateFrameUnsettled, actual.stored.Sequence)
	}
	return nil
}

// recoveryHolderSessions keeps the leader's live session judgement as the resolution's snapshot.
// The fault hook holds that snapshot before ResolveHolder receives it.
type recoveryHolderSessions struct {
	leaderHolderSessions
	faults *takeoverFaultHooks
	role   string
}

func (s recoveryHolderSessions) EntryState(entry session.SessionEntry) session.State {
	state := s.leaderHolderSessions.EntryState(entry)
	if state == session.Live {
		if pause := s.faults.faults().recoveryHolderLive; pause != nil {
			pause(s.role, entry.SessionID)
		}
	}
	return state
}

// recoverRoleStoredFrame is shared by HTTP, the relay, the kept walk and takeover arbitration.
// A validated fact starts it, but only the actual validated agent record ends recovery ownership.
// Recovery's copy check decides each acceptance of a replacement the stream stored late, at the
// resolution-fence return and the ordinary return alike (passLateReplacement): a copy that stores
// or already stands lets it accept, and a withdrawal mark sends it past the replacement with that
// replacement's stored envelope, as its own fence withdrawal does. No record says whether the
// holder already read a replacement, so the holder can receive the message more than once under
// that envelope's event id, and a replacement a mark withdrew is never the one accepted.
func recoverRoleStoredFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, original roleStoredFrame, role, recipient string) (roleStoredFrame, error) {
	message := recoveryMessage(original)
	// The bound stays on the original recovery started from: a replacement it goes past lends
	// recovery its stored envelope, whose own IssuedAt can be later, and a chain of marked
	// replacements must not extend the bound.
	issuedAt := time.UnixMilli(original.frame.IssuedAt)
	for {
		resolvedAt := cfg.now()
		resolved, err := roles.ResolveHolder(ctx, leaderRoleClaims{cfg.registry}, recoveryHolderSessions{leaderHolderSessions{cfg.sessions, cfg.clk()}, cfg.takeoverFaults, role}, role)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: read the replacement holder: %v", errLateFrameUnsettled, err)
		}
		if resolved.State != roles.Live || resolved.Holder == "" {
			return roleStoredFrame{}, fmt.Errorf("%w: role %s has no eligible live replacement holder", errLateFrameUnsettled, role)
		}
		if recipient != "" && resolved.Holder != recipient {
			return roleStoredFrame{}, fmt.Errorf("%w: role %s now belongs to %s, not the replacement target %s", errLateFrameUnsettled, role, resolved.Holder, recipient)
		}
		// Recovery owns an unstored outcome: a prior delivery or attempt is not storage.
		verdict := beforeForward(message, resolved.Holder, resolved.Entry, func(string, string) bool { return false })
		if verdict.kind != forwardAllowed {
			return roleStoredFrame{}, fmt.Errorf("%w: the replacement holder refuses recovery (judgment %d): %s", errLateFrameUnsettled, verdict.kind, verdict.refusal)
		}
		forward := roleForward{item: message, sessionID: resolved.Holder, holderEpoch: resolved.HolderEpoch}
		subject := contracts.LegacyAgentSubject(resolved.Holder)
		msgID := forward.msgID(subject)
		if original.stored.Subject == subject && original.stored.MsgID != "" {
			msgID = withdrawnForwardMsgID(original.stored.MsgID, original.stored.Sequence)
		}
		// Check after the blocking holder read and immediately before starting the forward.
		bound := holdBound{since: issuedAt, now: cfg.now}
		if bound.passed() {
			return roleStoredFrame{}, fmt.Errorf("%w: the withdrawn message is past its recovery bound", errLateFrameUnsettled)
		}
		if err := ctx.Err(); err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: the recovery operation ended before its forward: %v", errLateFrameUnsettled, err)
		}
		ack, err := cfg.forwardAndWait(ctx, subject, forward.forwarded(), msgID, roleForwardBound(), original.stored.Keep, bound)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: replacement forward: %v", errLateFrameUnsettled, err)
		}
		acknowledgedAt := cfg.now()
		stored, err := readStoredAt(ctx, cfg.client, subject, ack.Sequence)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: replacement receipt: %v", errLateFrameUnsettled, err)
		}
		raw, err := readRoleFrame(stored.Data)
		if err != nil {
			return roleStoredFrame{}, fmt.Errorf("%w: replacement receipt: %v", errLateFrameUnsettled, err)
		}
		stored = cfg.takeoverFaults.withStoredAt(stored)
		actual := roleStoredFrame{frame: raw.envelope(), stored: stored}
		if err := validateRoleWinner(actual, forward.forwarded(), subject, msgID, role); err != nil {
			return roleStoredFrame{}, err
		}
		if (!ack.Duplicate || ack.Resent) &&
			roles.ForwardStoredTooLate(resolvedAt, acknowledgedAt, listenerSendRequestBudget) &&
			roles.ForwardStoredTooLate(resolvedAt, stored.Time, listenerSendRequestBudget) &&
			frameStoredLate(actual.frame, stored.Time) {
			receipt, err := settleLateForwardWithdrawal(ctx, cfg, role, resolved.Holder, actual.frame, stored.Sequence, stored.Keep)
			if err == nil {
				err = receipt.readErr
			}
			if err != nil {
				return roleStoredFrame{}, fmt.Errorf("%w: withdraw the replacement stored past its resolution fence: %v", errLateFrameUnsettled, err)
			}
			if !receipt.withdrawn {
				passed, err := passLateReplacement(ctx, cfg, actual, role, resolved.Holder)
				if err != nil {
					return roleStoredFrame{}, err
				}
				if !passed {
					return actual, nil
				}
			}
			original = actual
			message = recoveryMessage(actual)
			continue
		}
		withdrawn, err := promptFrameWithdrawn(ctx, cfg, actual.frame, stored.Sequence, stored.Time, role)
		if err != nil {
			return actual, err
		}
		if !withdrawn {
			passed, err := passLateReplacement(ctx, cfg, actual, role, resolved.Holder)
			if err != nil {
				return roleStoredFrame{}, err
			}
			if !passed {
				return actual, nil
			}
			message = recoveryMessage(actual)
		}
		original = actual
	}
}

// passLateReplacement runs recovery's copy check (lateFrameCopy) on actual, the replacement
// recovery stored or met on holder's agent subject, when the stream stored it late
// (frameStoredLate), and reports whether a withdrawal mark stands for it, which sends recovery past
// it. Any other replacement, one that carries KeptAt among them, is accepted with no publish. Each
// late acceptance and each mark gone past has its line and its count, which add no read: joined by
// event id with the session relay's own-holder line and the kept walk's forwards, they tell how
// often a message reached its holder more than once, and the distinct stream_seq values of the
// go-past lines of one event id tell how many marked replacements its chain went past.
func passLateReplacement(ctx context.Context, cfg listenerDeliveryHandlerConfig, actual roleStoredFrame, role, holder string) (bool, error) {
	if !frameStoredLate(actual.frame, actual.stored.Time) {
		return false, nil
	}
	verdict, err := lateFrameCopy(ctx, cfg, actual.frame, actual.stored, role)
	if err != nil {
		return false, err
	}
	if verdict == lateMarkStands {
		cfg.roleRecoveryMarksPassed.Inc()
		cfg.logger.Info("listener recovery went past a marked replacement",
			slog.String("role", role),
			slog.String("event_id", actual.frame.EventID),
			slog.String("session_id", holder),
			slog.Uint64("stream_seq", actual.stored.Sequence))
		return true, nil
	}
	copied := verdict.copyLabel()
	cfg.roleLateAcceptances.Inc([2]string{"copy", copied})
	cfg.logger.Info("listener recovery accepted a late replacement",
		slog.String("role", role),
		slog.String("event_id", actual.frame.EventID),
		slog.String("session_id", holder),
		slog.String("copy", copied))
	return false, nil
}

// settleRoleStoredCopy classifies only prompt originals and writes nothing when no fact exists;
// late frames stay with lateFrameWithdrawn at its callers. The returned record is the actual
// canonical winner, possibly another envelope of the same named upstream event, never the pending
// HTTP request.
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
	key := strings.TrimPrefix(original.frame.DedupeKey, contracts.RoleForwardDedupePrefix)
	raw, err := readRoleFrame(stored.Data)
	if err != nil {
		return fmt.Errorf("%w: %v", errLateFrameUnsettled, err)
	}
	copy := raw.envelope()
	expectedID := takenFrameMsgID(key, role, seq)
	if stored.Subject != (keptLane{role: role, keepFor: original.stored.Keep.For}).subject() || stored.MsgID != expectedID || storedFrameRole(copy, "") != role || copy.EventID != original.frame.EventID || copy.Source != original.frame.Source || copy.SourceSession != original.frame.SourceSession {
		return fmt.Errorf("%w: arbitration receipt has another role, event or message id", errLateFrameUnsettled)
	}
	if isWithdrawnFrame(copy.DedupeKey, stored.MsgID, role) {
		// Preserve the old late-frame mark's disposition only after validating its complete
		// identity and meaning. A prompt mark is the index record handled above.
		if frameStoredLate(original.frame, original.stored.Time) && copy.Payload == "" {
			return nil
		}
		return fmt.Errorf("%w: a legacy mark is not a prompt replacement", errLateFrameUnsettled)
	}
	if copy.Topic == "" || copy.DedupeKey != takenFrameDedupeKey(key, seq) {
		return fmt.Errorf("%w: arbitration receipt is not this original's copied envelope", errLateFrameUnsettled)
	}
	return nil
}

// acknowledgedRoleForward settles the stored record a duplicate acknowledgement of a role lane's
// forward names. Its caller (roleForwarder.publish) calls it only for a duplicate.
func acknowledgedRoleForward(ctx context.Context, cfg listenerDeliveryHandlerConfig, forward roleForward, ack bus.StoredAck) error {
	subject := contracts.LegacyAgentSubject(forward.sessionID)
	original, err := readStoredFrame(ctx, cfg.client, cfg.takeoverFaults, subject, forward.forwarded(), ack.Sequence)
	if err != nil {
		return err
	}
	// The pending forward's role is the requested role: a valid fact for another role keeps the
	// 409 key conflict instead of recovering an original this forward did not ask for.
	requested := storedFrameRole(forward.item, storedFrameRole(original.frame, ""))
	_, _, err = settleRoleStoredCopy(ctx, cfg, original, requested, forward.sessionID)
	return err
}
