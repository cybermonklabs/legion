package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

const handoverRecordLife = contracts.DeliveryDuplicateWindow

var errHandoverUnrecorded = errors.New("the claim landed, but the handover record of the session it replaces did not store, so claim again")

func publishHandover(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, previous, successor string) error {
	if _, ok := bus.SessionConsumerName(successor); !ok {
		return nil
	}
	if refuse := cfg.takeoverFaults.faults().handoverRecordWrite; refuse != nil {
		if err := refuse(role, previous, successor); err != nil {
			return fmt.Errorf("%w: record the handover of %s's messages to %s for role %s: %w", errHandoverUnrecorded, previous, successor, role, err)
		}
	}
	writeCtx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, sendRequestBound(takeoverRecordWindow))
	defer cancel()
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli()}
	if err := cfg.client.WriteHandoverRecord(writeCtx, bus.HandoverSubject(role, previous, successor), record); err != nil {
		return fmt.Errorf("%w: record the handover of %s's messages to %s for role %s: %w", errHandoverUnrecorded, previous, successor, role, err)
	}
	return nil
}

func requestPrincipal(r *http.Request) string {
	if caller, ok := brokerCaller(r); ok {
		return caller.Principal()
	}
	return ciphertoken.IdentityPrincipal(verifiedPrincipal(r))
}

var errHandoverUnjudged = errors.New("the claim landed, but whether this claim may hand over the messages of the session it replaces could not be read, so claim again")

const handoverReadBound = roleHolderReadTimeout

// handoverRefusal is the rule a claim that landed and names replaced as the session it replaces
// (previous_session_id) is held to before the claim route writes replaced's handover record
// (publishHandover): it answers why the claim hands nothing over, or "" where it may. The
// claimant's credential (requestPrincipal), the claimant's last registration and replaced's last
// registration must all name one principal, none equal to none, each registration read from the
// known-session bucket's leader (session.KnownSessions.Read), where this listener's copy can be
// behind a registration another listener took a moment ago. A refused claim stands and writes no
// handover record, so nothing copies replaced's unread messages to the claimant, and replaced's
// consumer keeps them for replaced itself.
//
// A claim names any session it likes as the one it replaces, and a handover record's passes copy
// that session's direct messages to the claimant. The broker token a session holds proves the
// claimant is itself (sessionNotBound), not that it continues the session it names, so without
// this rule any session could name a stopped session - a person's among them - and read its
// messages. A Legion claim's fresh session and the session it replaces register on credentials of
// one principal, so that handover stands. An agent session that names a person's session is
// refused by design: its credential acts for its service, for another principal, or for that
// person on a project an operator's entry names, which is another principal than the person's own
// token (ciphertoken.Caller.Principal). So is a session of one of the person's Dispatch sign-ins
// that names the session of another, or of their own token: each sign-in is a principal of its
// own (oauthwire.ConsentedPrincipal). A credential that proves no principal acts for any session
// on every route already, and may name a session whose last registration proved none either,
// which is every handover on a listener its clients reach with no credential; it may not name a
// session that registered as a principal.
//
// A claim is refused where replaced's record does not say which principal replaced last
// registered as (recordedPrincipal): a session the bucket holds no record of (principalAbsent:
// none registered within the retention), one whose record names no principal a registration of
// this build recorded (principalUnrecorded, whatever wrote the record so: among those writes, a
// listener of an earlier build's, a registration as another principal that cleared it and has
// not written its own yet, and an interest change that created it after the session registered
// through a listener whose bucket was not open), and a store that cannot answer
// (principalUnavailable: its bucket is not open, a listener with no known-session store at all
// among them). The refused claim is answered 200 with a warning, and its client does not name
// replaced again, so replaced's messages stay on its own subject. Every claim is refused its
// handover while the bucket is not open (session.KnownSessions). What only a later claim can read
// is the error, wrapping errHandoverUnjudged: a read the leader did not answer, and a claimant
// whose own registration is not recorded with its principal, which its next registration writes.
// Dispatch lets a session answer a delivery attempt of the session it replaced only where a
// handover record names it and the two still register as one principal (sessionSuccessorsHandler),
// so that reply rule is held to this one too.
func handoverRefusal(ctx context.Context, clk clock.Timeouts, r *http.Request, known *session.KnownSessions, replaced, claimant string) (string, error) {
	previous, state, err := recordedPrincipal(ctx, clk, known, replaced)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errHandoverUnjudged, err)
	}
	switch state {
	case principalUnavailable:
		return knownBucketNotOpenRefusal, nil
	case principalAbsent:
		return fmt.Sprintf("this listener holds no record of the principal %s last registered as", replaced), nil
	case principalUnrecorded:
		return fmt.Sprintf("the record of %s names no principal that a registration through a listener of this build recorded", replaced), nil
	}
	own, state, err := recordedPrincipal(ctx, clk, known, claimant)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errHandoverUnjudged, err)
	}
	if state != principalRecorded {
		return "", fmt.Errorf("%w: the registration of %s is not recorded with its principal yet", errHandoverUnjudged, claimant)
	}
	principal := requestPrincipal(r)
	switch {
	case principal != own:
		return fmt.Sprintf("this claim's credential acts for another principal than the one %s last registered as", claimant), nil
	case principal != previous:
		return fmt.Sprintf("this claim's credential acts for another principal than the one %s last registered as", replaced), nil
	}
	return "", nil
}

const knownBucketNotOpenRefusal = "this listener's known-session bucket (envoy_known_sessions) is not open, so it can read no principal any session registered as, and records none"

const knownBucketNotOpenWarning = "this registration's principal is not recorded, since this listener's known-session bucket (envoy_known_sessions) is not open: until it opens, no claim through this listener is handed the unread messages of the session it replaces"

var knownBucketNotOpenWarnings struct {
	mu   sync.Mutex
	last time.Time
	held int
}

func warnKnownBucketNotOpen(logger *logging.Logger, now time.Time, sessionID string) {
	w := &knownBucketNotOpenWarnings
	w.mu.Lock()
	if !w.last.IsZero() && now.Sub(w.last) < time.Minute {
		w.held++
		w.mu.Unlock()
		return
	}
	held := w.held
	w.last, w.held = now, 0
	w.mu.Unlock()
	logger.Warn("listener registered a session with no principal recorded: its known-session bucket is not open, so it hands over no replaced session's messages until the bucket opens",
		slog.String("bucket", bus.KnownSessionBucket),
		slog.String("session_id", sessionID),
		slog.Int("held_back", held))
}

func handoverRefusedWarning(role, replaced string, took bool, why string) string {
	warning := fmt.Sprintf("no message of %s is handed over to this session: %s", replaced, why)
	if took {
		warning += fmt.Sprintf("; the messages of role %s that %s had not read go to the role's holder, as they do for every claim that takes a role", role, replaced)
	}
	return warning
}

func claimHandover(ctx context.Context, r *http.Request, d *listenerDeps, logger *logging.Logger, role, replaced, claimant string, took bool) (string, error) {
	switch {
	case replaced == "":
		return "", nil
	case d.delivery.edge != nil:
		return fmt.Sprintf("this edge listener hands over no messages: the unread messages of %s stay on its own subject, and a claim through a shared listener hands them to this session", replaced), nil
	}
	why, err := handoverRefusal(ctx, d.clk(), r, d.known, replaced, claimant)
	switch {
	case err != nil:
		return "", err
	case why != "":
		logger.Info("listener role claim hands over no message of the session it replaces: the rule that holds a handover to one principal refused it, for the reason logged",
			slog.String("role", role),
			slog.String("previous_session_id", replaced),
			slog.String("session_id", claimant),
			slog.String("reason", why))
		return handoverRefusedWarning(role, replaced, took, why), nil
	}
	return "", publishHandover(ctx, *d.delivery, role, replaced, claimant)
}

func handoverStands(ctx context.Context, clk clock.Timeouts, known *session.KnownSessions, previous, successor string) (string, bool, error) {
	principal, state, err := recordedPrincipal(ctx, clk, known, previous)
	switch {
	case err != nil:
		return "", false, err
	case state == principalUnavailable:
		return "", false, fmt.Errorf("read the principal %s last registered as: %w", previous, session.ErrKnownSessionsUnavailable)
	case state != principalRecorded:
		return "", false, nil
	}
	other, state, err := recordedPrincipal(ctx, clk, known, successor)
	return principal, state == principalRecorded && other == principal, err
}

type handoverFence struct {
	cfg       listenerDeliveryHandlerConfig
	previous  string
	successor string
	principal string
	judged    bool
}

func (f *handoverFence) judge(ctx context.Context) (passVerdict, error) {
	live, err := sessionLiveNow(ctx, f.cfg, f.previous)
	if err != nil {
		return passCopies, fmt.Errorf("read %s's registration: %w", f.previous, err)
	}
	if live {
		return passWaits, nil
	}
	principal, stands, err := handoverStands(ctx, f.cfg.clk(), f.cfg.known, f.previous, f.successor)
	if err != nil {
		return passCopies, err
	}
	if !stands || (f.judged && principal != f.principal) {
		return passRefused, nil
	}
	f.principal, f.judged = principal, true
	return passCopies, nil
}

type principalRecord uint8

const (
	principalUnavailable principalRecord = iota
	principalAbsent
	principalUnrecorded
	principalRecorded
)

func recordedPrincipal(ctx context.Context, clk clock.Timeouts, known *session.KnownSessions, sessionID string) (string, principalRecord, error) {
	readCtx, cancel := clock.WithShownTimeout(clk, ctx, sendRequestBound(handoverReadBound))
	defer cancel()
	record, found, err := known.Read(readCtx, sessionID)
	switch {
	case errors.Is(err, session.ErrKnownSessionsUnavailable):
		return "", principalUnavailable, nil
	case err != nil:
		return "", principalUnavailable, fmt.Errorf("read the principal %s last registered as: %w", sessionID, err)
	case !found:
		return "", principalAbsent, nil
	case !record.PrincipalRecorded:
		return "", principalUnrecorded, nil
	}
	return record.Principal, principalRecorded, nil
}

func sessionLiveNow(ctx context.Context, cfg listenerDeliveryHandlerConfig, sessionID string) (bool, error) {
	if cfg.sessions == nil {
		return false, errors.New("this listener holds no session registry")
	}
	_, _, err := liveSessionEntry(ctx, cfg.clk(), cfg.sessions, sessionID, roleHolderReadBound(), sessionIsLive, cfg.sessions.RefreshFromLeader)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

func messageToSession(frame roleFrame, subject, session string) bool {
	if named, underForm := formSession(subject); underForm {
		return named == session
	}
	topic, err := fieldText("topic", frame.topic)
	return err == nil && topic != "" && slices.Contains(contracts.TopicForms(topic), contracts.LegacyAgentSubject(session))
}

func handOverDirectFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, previous, successor string, frame roleFrame, message bus.StoredMessage) error {
	item := frame.envelope()
	handed := item
	handed.Topic = contracts.LegacyAgentSubject(successor)
	handed.DedupeKey = takenFrameDedupeKey(item.DedupeKey, message.Sequence)
	if handed.EventID == "" {
		handed.EventID = handedOverEventID(previous, message.Sequence)
	}
	store := func(body contracts.Envelope, msgID string) error {
		_, err := publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
			return cfg.keepPublish(ctx, handed.Topic, body, msgID, bus.ForwardKeep(message.Keep.Origin, bus.Keep{}))
		})
		return err
	}
	err := store(handed, handedOverMsgID(successor, handed.EventID))
	var tooLarge *bus.MessageTooLargeError
	if !errors.As(err, &tooLarge) {
		if err != nil {
			return fmt.Errorf("hand %s's message %s over to %s: %w", previous, handed.EventID, successor, err)
		}
		return nil
	}
	notice, err := handedOverTooLargeNotice(ctx, cfg, successor, handed, message, tooLarge)
	if err == nil {
		err = store(notice, bus.ForwardMsgID(notice.DedupeKey, handed.Topic))
	}
	if err != nil && !forwardRefused(err) {
		return fmt.Errorf("hand %s's message %s over to %s as the notice of a copy too large to store: %w", previous, handed.EventID, successor, err)
	}
	cfg.logger.Warn("listener handed over a notice in place of a message too large to hand over",
		slog.String("previous_session_id", previous), slog.String("session_id", successor), slog.String("event_id", handed.EventID),
		slog.String("notice_event_id", notice.EventID), slog.Uint64("sequence", message.Sequence), slog.Any("error", err))
	return nil
}

func handedOverTooLargeNotice(ctx context.Context, cfg listenerDeliveryHandlerConfig, successor string, handed contracts.Envelope, message bus.StoredMessage, refusal *bus.MessageTooLargeError) (contracts.Envelope, error) {
	eventID, err := keptTooLargeNoticeID(ctx, cfg.client, message.Sequence)
	if err != nil {
		return contracts.Envelope{}, err
	}
	return tooLargeNotice(eventID, tooLargeCopy{item: handed, subject: message.Subject, data: message.Data, sequence: message.Sequence,
		recipient: successor, origin: message.Keep.Origin}, refusal)
}

func handedOverMsgID(successor, eventID string) string {
	return contracts.LegacyAgentSubject(successor) + ":handover:" + eventID
}

func handedOverEventID(previous string, seq uint64) string {
	sum := sha256.Sum256([]byte("handover:" + previous + ":" + strconv.FormatUint(seq, 10)))
	return hex.EncodeToString(sum[:16])
}
