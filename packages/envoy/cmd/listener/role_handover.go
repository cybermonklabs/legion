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
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const handoverRecordLife = contracts.DeliveryDuplicateWindow

const handoverPendingMetric = "envoy_listener_handovers_pending_total"

func newHandoversPending(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(handoverPendingMetric, "Handover passes that copied nothing because the replaced session's known-session record is absent while its subject holds a message a pass would copy, or whose check for such a message did not finish, each logged at ERROR")
	counter.Declare()
	return counter
}

const handoverPendingLine = "listener held a handover: the replaced session has no known-session record"

const handoverNoticeRefusedLine = "listener could not send the pending handover notice"

const (
	handoverMailFound      = "found mail"
	handoverMailUnfinished = "did not finish"
)

const handoverMailCheckWindow = 30 * time.Second

var errHandoverUnrecorded = errors.New("the claim landed, but the handover record of the session it replaces did not store, so claim again")

func handoverRefusalText(err error, role string) string {
	stated := errHandoverUnrecorded
	if errors.Is(err, errHandoverUnjudged) {
		stated = errHandoverUnjudged
	}
	return fmt.Sprintf("%s (role %s)", stated, role)
}

func publishHandover(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, previous, successor string) error {
	if _, ok := bus.SessionConsumerName(successor); !ok {
		return nil
	}
	if refuse := cfg.takeoverFaults.faults().handoverRecordWrite; refuse != nil {
		if err := refuse(role, previous, successor); err != nil {
			return handoverUnrecorded(role, previous, successor, err)
		}
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli()}
	if err := cfg.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, previous, successor), record); err != nil {
		return handoverUnrecorded(role, previous, successor, err)
	}
	return nil
}

func checkHandover(role, previous, successor string) error {
	if _, ok := bus.SessionConsumerName(successor); !ok {
		return nil
	}
	if err := bus.CheckFilterSubject(bus.HandoverSubject(role, previous, successor)); err != nil {
		return handoverUnrecorded(role, previous, successor, err)
	}
	return nil
}

func handoverUnrecorded(role, previous, successor string, err error) error {
	return fmt.Errorf("%w: record the handover of %s's messages to %s for role %s: %w", errHandoverUnrecorded, previous, successor, role, err)
}

func tellHandoverPending(ctx context.Context, cfg listenerDeliveryHandlerConfig, role, previous, successor string, at, endsAt time.Time) error {
	if _, ok := bus.SessionConsumerName(successor); !ok {
		return nil
	}
	if _, controller := bus.ControllerNoticeLane(role); controller {
		return nil
	}
	path, err := chooseSessionNoticePath(ctx, cfg, successor)
	if err != nil {
		return err
	}
	if path.refusal != nil {
		cfg.logger.Error(handoverNoticeRefusedLine,
			slog.String("role", role), slog.String("previous_session_id", previous),
			slog.String("session_id", successor), slog.String("error", path.refusal.Error()))
		return nil
	}
	identity, err := cfg.client.HandoverNoticeIdentity(ctx, role, previous, successor, newNoticeIdentity())
	if err != nil {
		return err
	}
	notice, msgID, err := identifyNotice(handoverPendingNoticeBody(previous, successor, at, endsAt), identity)
	if err != nil {
		return err
	}
	notice.SourceEventID = notice.EventID
	if err := publishNoticeToOrdinarySession(ctx, cfg, path, notice, msgID); err != nil && !errors.Is(err, bus.ErrAutomaticDeliveryIneligible) {
		return fmt.Errorf("tell %s that the handover of %s's messages is pending: %w", successor, previous, err)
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
// (publishHandover): it answers passCopies where the claim hands replaced's unread messages over,
// passPending where the claim writes the record but the handover is pending, replaced's record
// being absent (principalAbsent), and passRefused, with why, where the claim hands nothing over.
// The claimant's credential (requestPrincipal), the claimant's last registration and replaced's
// last registration must all name one principal, none equal to none, each registration read from
// the known-session bucket's leader (session.KnownSessions.Read), where this listener's copy can
// be behind a registration another listener took a moment ago. A refused claim stands and writes
// no handover record, so nothing copies replaced's unread messages to the claimant, and replaced's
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
// A claim is refused where replaced's record names no principal a registration of this build
// recorded (principalUnrecorded, whatever wrote the record so: a listener of an earlier build, or
// a registration as another principal that cleared it and has not written its own yet), and where
// the store cannot answer (principalUnavailable: its bucket is not open, a listener with no
// known-session store at all among them). The refused claim is answered 200 with a warning, and
// its client does not name replaced again, so replaced's messages stay on its own subject. Every
// claim is refused its handover while the bucket is not open (session.KnownSessions). A replaced
// session the bucket holds no record of (principalAbsent) is no refusal, since that record can be
// lost while the session's unread messages stand: where the claimant's own side passes - its
// registration recorded with the credential's principal - the handover is pending, and the claim
// route writes the record as for an allowed one (claimHandover). Its passes copy nothing until a
// record of replaced names the claimant's principal (passPending), so a claim that names a
// session it does not continue reads none of that session's messages, and is told only that the
// handover is pending and when the handover record ends (handoverPendingNotice).
// What only a later claim can read is the error, wrapping errHandoverUnjudged: a read the leader
// did not answer, and a claimant whose own registration is not recorded with its principal, which
// its next registration writes.
// Dispatch lets a session answer a delivery attempt of the session it replaced only where a
// handover record or the replaced session's last list entry names it and the two are one principal
// (sessionSuccessorsHandler), so that reply rule is held to this one too.
//
// Where the private rule hides replaced from the caller, or cannot judge it (unseen), a refusal for
// what replaced's record says would tell that replaced exists. It is passToldPending with why instead: the
// claim is refused as above and writes no handover record, and the claimant is told what a claim that
// names a session with no record is told (claimHandover), or is refused as that claim is where the role
// and the two session ids are too long together for a record's subject (checkHandover).
func handoverRefusal(ctx context.Context, clk clock.Timeouts, r *http.Request, known *session.KnownSessions, replaced, claimant string, unseen bool) (string, passVerdict, error) {
	const unrecorded = "the record of %s names no principal that a registration through a listener of this build recorded"
	previous, state, err := recordedPrincipal(ctx, clk, known, replaced)
	if err != nil {
		return "", passRefused, fmt.Errorf("%w: %w", errHandoverUnjudged, err)
	}
	switch {
	case state == principalUnavailable:
		return knownBucketNotOpenRefusal, passRefused, nil
	case state == principalUnrecorded && !unseen:
		return fmt.Sprintf(unrecorded, replaced), passRefused, nil
	}
	own, ownState, err := recordedPrincipal(ctx, clk, known, claimant)
	if err != nil {
		return "", passRefused, fmt.Errorf("%w: %w", errHandoverUnjudged, err)
	}
	if ownState != principalRecorded {
		return "", passRefused, fmt.Errorf("%w: the registration of %s is not recorded with its principal yet", errHandoverUnjudged, claimant)
	}
	principal := requestPrincipal(r)
	switch {
	case principal != own:
		return fmt.Sprintf("this claim's credential acts for another principal than the one %s last registered as", claimant), passRefused, nil
	case state == principalAbsent:
		return "", passPending, nil
	case state == principalUnrecorded:
		return fmt.Sprintf(unrecorded, replaced), passToldPending, nil
	case principal != previous:
		refusal := passRefused
		if unseen {
			refusal = passToldPending
		}
		return fmt.Sprintf("this claim's credential acts for another principal than the one %s last registered as", replaced), refusal, nil
	}
	return "", passCopies, nil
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
	return fmt.Sprintf("no message of %s is handed over to this session: %s", replaced, why) + tookRoleWarning(role, replaced, took)
}

func handoverPendingWarning(role, replaced string, took bool) string {
	return fmt.Sprintf("the handover of the unread messages of %s to this session is pending: this listener holds no record of the principal %s last registered as, so those messages wait, and they are handed to this session only once a known-session record shows that both sessions register as one principal", replaced, replaced) +
		tookRoleWarning(role, replaced, took)
}

func tookRoleWarning(role, replaced string, took bool) string {
	if !took {
		return ""
	}
	return fmt.Sprintf("; the messages of role %s that %s had not read go to the role's holder, as they do for every claim that takes a role", role, replaced)
}

func claimHandover(ctx context.Context, r *http.Request, d *listenerDeps, logger *logging.Logger, role, replaced, claimant string, took bool) (string, error) {
	switch {
	case replaced == "":
		return "", nil
	case d.delivery.edge != nil:
		return fmt.Sprintf("this edge listener hands over no messages: the unread messages of %s stay on its own subject, and a claim through a shared listener hands them to this session", replaced), nil
	}
	hidden, hideErr := d.privateProjects.holdOf(r).hidesSession(d.sessions, d.known, replaced)
	unseen := hidden || hideErr != nil
	took = took && !unseen
	why, verdict, err := handoverRefusal(ctx, d.clk(), r, d.known, replaced, claimant, unseen)
	if err != nil {
		return "", err
	}
	claim := []slog.Attr{
		slog.String("role", role),
		slog.String("previous_session_id", replaced),
		slog.String("session_id", claimant),
	}
	if hideErr != nil {
		claim = append(claim, slog.String("unjudged", hideErr.Error()))
	}
	writeCtx, cancel := clock.WithShownTimeout(d.delivery.clk(), ctx, sendRequestBound(takeoverRecordWindow))
	defer cancel()
	switch verdict {
	case passRefused, passToldPending:
		logger.Info("listener role claim hands over no message of the session it replaces: the rule that holds a handover to one principal refused it, for the reason logged",
			append(claim, slog.String("reason", why), slog.Bool("told_pending", verdict == passToldPending))...)
		if verdict == passRefused {
			return handoverRefusedWarning(role, replaced, took, why), nil
		}
		if err := checkHandover(role, replaced, claimant); err != nil {
			return "", err
		}
	default:
		if err := publishHandover(writeCtx, *d.delivery, role, replaced, claimant); err != nil || verdict == passCopies {
			return "", err
		}
		logger.Info("listener role claim wrote a pending handover of the session it replaces: no known-session record says which principal that session registered as, so the record's passes copy nothing until one shows both sessions register as one principal", claim...)
	}
	if unseen {
		at := d.delivery.now()
		if _, err := publishPastInProcess(writeCtx, d.delivery.clk(), func() (bus.StoredAck, error) {
			return bus.StoredAck{}, tellHandoverPending(writeCtx, *d.delivery, role, replaced, claimant, at, at.Add(handoverRecordLife))
		}); err != nil {
			return "", fmt.Errorf("%w: %w", errHandoverUnrecorded, err)
		}
	}
	return handoverPendingWarning(role, replaced, took), nil
}

func handoverStands(ctx context.Context, clk clock.Timeouts, known *session.KnownSessions, previous, successor string) (string, passVerdict, error) {
	principal, state, err := recordedPrincipal(ctx, clk, known, previous)
	switch {
	case err != nil:
		return "", passRefused, err
	case state == principalUnavailable:
		return "", passRefused, fmt.Errorf("read the principal %s last registered as: %w", previous, session.ErrKnownSessionsUnavailable)
	case state == principalAbsent:
		return "", passPending, nil
	case state != principalRecorded:
		return "", passRefused, nil
	}
	other, state, err := recordedPrincipal(ctx, clk, known, successor)
	switch {
	case err != nil:
		return "", passRefused, err
	case state != principalRecorded || other != principal:
		return principal, passRefused, nil
	}
	return principal, passCopies, nil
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
	principal, verdict, err := handoverStands(ctx, f.cfg.clk(), f.cfg.known, f.previous, f.successor)
	switch {
	case err != nil:
		return passCopies, err
	case verdict != passCopies:
		return verdict, nil
	case f.judged && principal != f.principal:
		return passRefused, nil
	}
	f.principal, f.judged = principal, true
	return passCopies, nil
}

func handoverPending(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord, successor string, at, endsAt time.Time) error {
	told := tellHandoverPending(ctx, cfg, record.Role, record.Previous, successor, at, endsAt)
	check, cancel := clock.WithShownTimeout(cfg.clk(), ctx, handoverMailCheckWindow)
	unread, err := handoverUnread(check, cfg, record)
	unfinished := err != nil && ctx.Err() == nil && (check.Err() != nil || errors.Is(err, bus.ErrUnreadableSubject))
	cancel()
	mailCheck := handoverMailFound
	switch {
	case unfinished:
		mailCheck = handoverMailUnfinished
	case err != nil:
		return errors.Join(told, err)
	case !unread:
		return told
	}
	cfg.logger.Error(handoverPendingLine,
		slog.String("role", record.Role),
		slog.String("previous_session_id", record.Previous),
		slog.String("session_id", successor),
		slog.String("record_ends_at", endsAt.UTC().Format(time.RFC3339)),
		slog.String("mail_check", mailCheck))
	cfg.handoversPending.Inc()
	return told
}

func handoverUnread(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord) (bool, error) {
	next, _, err := floorStart(ctx, cfg, record.Previous)
	if err != nil {
		return false, err
	}
	return scanHoldsUnread(ctx, cfg, newTakenSubjectScan(cfg.client, record.Previous, 0, cfg.mailList), record, next, true)
}

func scanHoldsUnread(ctx context.Context, cfg listenerDeliveryHandlerConfig, scan *takenSubjectScan, record bus.TakeoverRecord, next uint64, handover bool) (bool, error) {
	base := takeoverBase(record)
	stall := cfg.takeoverFaults.faults().mailCheckRead
	for {
		if stall != nil {
			if err := stall(ctx, record.Previous); err != nil {
				return false, err
			}
		}
		message, err := scan.next(ctx, next)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("read %s's own subjects after %d: %w", record.Previous, next, err)
		}
		judged := judgeSource(cfg, message.Subject, message.Keep.Origin, message.Data)
		if copyrules.LaneMessageRefusal(message.Subject, message.HeaderBlock) == "" && judged.reason == "" {
			if _, kind := takenMessage(message, record, handover, base); kind == takenRoleCopy || kind == takenDirectCopy {
				return true, nil
			}
		}
		next = message.Sequence + 1
	}
}

const handoverPendingNoticePrefix = "envoy.handover-pending."
const handoverPendingSummaryPrefix = "The handover to you of the messages of session "

func handoverPendingNoticeBody(previous, successor string, at, endsAt time.Time) contracts.Envelope {
	previous = rolenotice.ShownValue(previous)
	text := strings.Join([]string{
		handoverPendingSummaryPrefix + previous + " is pending.",
		"Envoy has no record of the principal that " + previous + " registered as, so Envoy cannot confirm that you and " + previous + " are the same principal.",
		"Any message that " + previous + " did not read waits. Envoy hands such messages to you only when a record of " + previous + " shows that you and " + previous + " are the same principal.",
		"The record of this handover ends at " + endsAt.UTC().Format(time.RFC3339) + ". After it ends, Envoy hands you no message of " + previous + ".",
	}, "\n")
	return contracts.Envelope{
		Source:         "envoy",
		Topic:          contracts.LegacyAgentSubject(successor),
		IssuedAt:       at.UnixMilli(),
		PayloadSummary: handoverPendingSummaryPrefix + previous + " is pending.",
		Payload:        text,
		TraceID:        id.New(),
	}
}

func identifiedSessionNotice(sessionID, subject, messageID string, item contracts.Envelope) bool {
	agent := contracts.LegacyAgentSubject(sessionID)
	if item.Source != "envoy" || item.SourceSession != "" || item.Role != "" || item.Topic != agent {
		return false
	}
	if subject != agent {
		lane, err := native.NoticeSubject(contracts.NoProject, sessionID)
		if err != nil || subject != lane {
			return false
		}
	}
	form, _, ok := native.ParseLaneMessageID(messageID)
	key, keyed := strings.CutPrefix(item.DedupeKey, bus.PublishDedupePrefix)
	return ok && form == native.LaneMessageIDNoticeKept && keyed && isOriginSizeDigest(key) && isOriginSizeDigest(item.EventID)
}

func isHandoverPendingNotice(sessionID, subject, messageID string, item contracts.Envelope) bool {
	if identifiedSessionNotice(sessionID, subject, messageID, item) {
		return item.SourceEventID == item.EventID && handoverPendingText(item)
	}
	if item.Source != "envoy" || item.SourceSession != "" || item.Role != "" ||
		subject != contracts.LegacyAgentSubject(sessionID) || item.Topic != subject || item.SourceEventID != item.EventID {
		return false
	}
	if strings.HasPrefix(item.DedupeKey, handoverPendingNoticePrefix) {
		return strings.HasSuffix(item.DedupeKey, "."+sessionID) && messageID == item.DedupeKey &&
			item.EventID == id.Keyed(item.DedupeKey)
	}
	digest, handed := strings.CutPrefix(item.DedupeKey, contracts.TakeoverKeyPrefix)
	if !handed || !isOriginSizeDigest(digest) || !isOriginSizeDigest(item.EventID) ||
		messageID != handedOverMsgID(sessionID, item.EventID) {
		return false
	}
	return handoverPendingText(item)
}

func handoverPendingText(item contracts.Envelope) bool {
	lines := strings.SplitN(item.Payload, "\n", 5)
	return len(lines) == 4 && lines[0] == item.PayloadSummary &&
		strings.HasPrefix(lines[0], handoverPendingSummaryPrefix) && strings.HasSuffix(lines[0], " is pending.") &&
		strings.HasPrefix(lines[3], "The record of this handover ends at ")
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

func messageToSession(frame copyrules.StoredFrame, session string) bool {
	if frame.Refusal() != "" {
		return false
	}
	if named, underForm := formSession(frame.Subject()); underForm {
		return named == session
	}
	raw, err := frame.RoleFrame()
	return err == nil && raw.TopicText != "" && slices.Contains(contracts.TopicForms(raw.TopicText), contracts.LegacyAgentSubject(session))
}

func directHandoverClass(item contracts.Envelope, message bus.StoredMessage) (string, error) {
	if item.ValidateDispatchDeliveryClass() != nil {
		return "", bus.ControllerDeliveryClassError(message.Subject, item)
	}
	class := item.DispatchDeliveryClass()
	switch class {
	case contracts.ControllerDeliveryArchitect:
		return class, nil
	case "", contracts.ControllerDeliveryDeliberate, contracts.ControllerDeliveryRoutine, contracts.ControllerDeliverySearch:
	default:
		return "", bus.ControllerDeliveryClassError(message.Subject, item)
	}
	if class == "" && item.Source == "dispatch" {
		if mail, historical := historicalStoredDirectMail(message); historical && mail.Deliberate {
			return contracts.ControllerDeliveryDeliberate, nil
		}
		return "", bus.ControllerDeliveryClassError(message.Subject, item)
	}
	if len(message.HeaderBlock) != 0 {
		header, err := nats.DecodeHeadersMsg(message.HeaderBlock)
		if err != nil {
			return "", fmt.Errorf("read delivery admission for handover of sequence %d: %w", message.Sequence, err)
		}
		if !automaticHandoverClass(class) && header.Get(bus.ControllerDeliveryEpochHeader) != "" {
			return "", bus.ControllerDeliveryClassError(message.Subject, item)
		}
	}
	return class, nil
}

func automaticHandoverClass(class string) bool {
	return class == contracts.ControllerDeliveryRoutine || class == contracts.ControllerDeliverySearch
}

func directHandoverRetry(item contracts.Envelope, message bus.StoredMessage) (automatic bool, refused error) {
	class, err := directHandoverClass(item, message)
	if err != nil && item.Source == "dispatch" {
		return false, err
	}
	return automaticHandoverClass(class) || class == contracts.ControllerDeliveryArchitect, nil
}

func handOverDirectFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, previous, successor string, frame copyrules.StoredFrame, message bus.StoredMessage) error {
	if refusal := frame.Refusal(); refusal != "" {
		return fmt.Errorf("handover frame: %s", refusal)
	}
	item := frame.Envelope()
	class, err := directHandoverClass(item, message)
	if err != nil {
		return err
	}
	if class == contracts.ControllerDeliveryArchitect {
		capped, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleForwardBound())
		defer cancel()
		ctx = capped
		streamID, err := cfg.client.StreamID(ctx)
		if err != nil {
			return err
		}
		return returnControllerArchitectCopy(ctx, cfg.client, "", false, bus.ControllerArchitectReturnRequest{
			SessionID: previous, StreamID: streamID, Sequence: message.Sequence, Handover: true, MessageID: message.MsgID,
		})
	}
	handed := item
	if class == contracts.ControllerDeliveryDeliberate && item.DispatchDeliveryClass() == "" {
		handed.ControllerDelivery = class
		handed = handed.ForBroker()
	}
	if item.Sender != nil {
		var entry session.SessionEntry
		hold := cfg.private.storageHold(nil)
		if cfg.private != nil {
			recipient, _ := cfg.sessions.Get(successor)
			hold = cfg.private.storageHold(cfg.private.directReaders(recipient))
			entry, _ = cfg.sessions.Get(item.Sender.SessionID)
		}
		handed.Sender = reduceSenderStamp(item.Sender, hold, cfg.sessions, cfg.known, entry)
	}
	handed.Topic = contracts.LegacyAgentSubject(successor)
	guarded := automaticHandoverClass(class)
	if guarded {
		if err := cfg.checkRoleForwardDelivery(handed.Topic, handed); err != nil {
			return err
		}
		capped, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleForwardBound())
		defer cancel()
		ctx = capped
	}
	handed.DedupeKey = takenFrameDedupeKey(item.DedupeKey, item.Source, message.Sequence)
	if handed.EventID == "" {
		handed.EventID = handedOverEventID(previous, message.Sequence)
	}
	msgID, keep := handedOverMsgID(successor, handed.EventID), bus.ForwardKeep(message.Keep.Origin, bus.Keep{})
	keep.OriginDropped = originDropReport(cfg, originCopyHandover, keep.Origin)
	_, err = publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
		if guarded {
			return cfg.publishAutomaticEnvelope(ctx, successor, handed.Topic, handed, msgID, keep)
		}
		return cfg.keepPublish(ctx, handed.Topic, handed, msgID, keep)
	})
	if err != nil {
		return fmt.Errorf("hand %s's message %s over to %s: %w", previous, handed.EventID, successor, err)
	}
	if _, publishers := contracts.PublisherOf(handed.Source); (publishers || handed.Source == "envoy") && strings.HasPrefix(keep.Origin, contracts.AgentTopicPrefix) {
		cfg.logger.Info(publishersHandOverLine,
			slog.String("source", handed.Source),
			slog.String("event_id", handed.EventID),
			slog.String("previous_session_id", previous),
			slog.String("session_id", successor),
			slog.String("origin_subject", keep.Origin))
	}
	return nil
}

func handedOverMsgID(successor, eventID string) string {
	return contracts.LegacyAgentSubject(successor) + bus.HandedOverMark + eventID
}

func addressedSubject(message bus.StoredMessage, item contracts.Envelope) string {
	origin := message.Keep.Origin
	if mayBeHandedOver(message, item) && origin == contracts.LegacyAgentSubject(contracts.SubjectSession(origin)) {
		return ""
	}
	return origin
}

func mayBeHandedOver(message bus.StoredMessage, item contracts.Envelope) bool {
	if bus.KeyedMessageID(message.MsgID) {
		return strings.HasPrefix(item.DedupeKey, contracts.TakeoverKeyPrefix) || strings.HasPrefix(item.DedupeKey, bus.PublishDedupePrefix)
	}
	return strings.HasPrefix(message.MsgID, message.Subject+bus.HandedOverMark)
}

func handedOverEventID(previous string, seq uint64) string {
	sum := sha256.Sum256([]byte("handover:" + previous + ":" + strconv.FormatUint(seq, 10)))
	return hex.EncodeToString(sum[:16])
}
