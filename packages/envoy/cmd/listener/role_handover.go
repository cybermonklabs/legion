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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

const handoverRecordLife = contracts.DeliveryDuplicateWindow

// handoverPendingMetric counts the handover passes that log handoverPendingLine
// (listenerDeliveryHandlerConfig.handoversPending).
const handoverPendingMetric = "envoy_listener_handovers_pending_total"

// newHandoversPending registers handoverPendingMetric on met, declared at 0 so an increase() over
// the first pending pass sees it rise rather than a series that starts at 1.
func newHandoversPending(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(handoverPendingMetric, "Handover passes that copied nothing because the replaced session's known-session record is absent while its subject holds a message a pass would copy, or whose check for such a message did not finish, each logged at ERROR")
	counter.Declare()
	return counter
}

// handoverPendingLine is the ERROR a handover pass logs when it copies nothing because the
// replaced session's known-session record is absent while that session's subject holds a message
// the pass would copy (handoverUnread), or while the check for one did not finish; its mail_check
// field says which (handoverMailFound, handoverMailUnfinished). The AWS listener's
// handover-pending alarm matches it by this text (packages/envoy/infra/aws/rendering,
// ListenerLogSignals), so it never changes on its own.
const handoverPendingLine = "listener held a handover: the replaced session has no known-session record"

// handoverMailFound and handoverMailUnfinished are the values of handoverPendingLine's mail_check
// field: the pass's mail check found a message a pass would copy, or ran out of its time
// (handoverMailCheckWindow) before it answered. The runbook texts quote them, so neither
// changes on its own.
const (
	handoverMailFound      = "found mail"
	handoverMailUnfinished = "did not finish"
)

// handoverMailCheckWindow bounds a pending pass's mail check (handoverUnread) on the listener's
// clock (cfg.clk()). The check reads the replaced session's subject one message at a time, past
// the scan bound a copying pass keeps to (keptScanBound), so a subject of many messages no pass
// copies could hold it for the whole of the handover's window (roleKeepHandoverWindow), which the
// passes of every record of the role and the hand-over of its kept lanes share: the pass would
// then have no time left to write its record (takeoverRecordWindow), and the passes after it
// none to run. Half a minute is a twentieth of that window. A check that ends on this bound pages
// as one that found mail (handoverMailUnfinished), so a subject too long to read within it pages
// at every sweep rather than at none.
const handoverMailCheckWindow = 30 * time.Second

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
// handover record names it and the two still register as one principal (sessionSuccessorsHandler),
// so that reply rule is held to this one too.
func handoverRefusal(ctx context.Context, clk clock.Timeouts, r *http.Request, known *session.KnownSessions, replaced, claimant string) (string, passVerdict, error) {
	previous, state, err := recordedPrincipal(ctx, clk, known, replaced)
	if err != nil {
		return "", passRefused, fmt.Errorf("%w: %w", errHandoverUnjudged, err)
	}
	switch state {
	case principalUnavailable:
		return knownBucketNotOpenRefusal, passRefused, nil
	case principalUnrecorded:
		return fmt.Sprintf("the record of %s names no principal that a registration through a listener of this build recorded", replaced), passRefused, nil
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
	case principal != previous:
		return fmt.Sprintf("this claim's credential acts for another principal than the one %s last registered as", replaced), passRefused, nil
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

// handoverPendingWarning is the warning a claim of role that named replaced as the session it
// replaces is answered with when handoverRefusal found the handover pending: the claim wrote
// replaced's handover record, but no known-session record says which principal replaced
// registered as, so replaced's unread messages wait on its own subject, and the record's passes
// hand them to this session only once a record shows both sessions register as one principal
// (passPending), but for what a claim that took role from replaced moves (tookRoleWarning).
func handoverPendingWarning(role, replaced string, took bool) string {
	return fmt.Sprintf("the handover of the unread messages of %s to this session is pending: this listener holds no record of the principal %s last registered as, so those messages wait, and they are handed to this session only once a known-session record shows that both sessions register as one principal", replaced, replaced) +
		tookRoleWarning(role, replaced, took)
}

// tookRoleWarning is what a handover warning adds for a claim that took role from replaced while
// replaced still held it (took), and "" for any other: the role's own messages, which replaced had
// not read, go to the role's holder as they do for every claim that takes a role from another
// session (publishTakeover), since they were sent to the role and not to replaced.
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
	why, verdict, err := handoverRefusal(ctx, d.clk(), r, d.known, replaced, claimant)
	switch {
	case err != nil:
		return "", err
	case verdict == passRefused:
		logger.Info("listener role claim hands over no message of the session it replaces: the rule that holds a handover to one principal refused it, for the reason logged",
			slog.String("role", role),
			slog.String("previous_session_id", replaced),
			slog.String("session_id", claimant),
			slog.String("reason", why))
		return handoverRefusedWarning(role, replaced, took, why), nil
	}
	if err := publishHandover(ctx, *d.delivery, role, replaced, claimant); err != nil || verdict != passPending {
		return "", err
	}
	logger.Info("listener role claim wrote a pending handover of the session it replaces: no known-session record says which principal that session registered as, so the record's passes copy nothing until one shows both sessions register as one principal",
		slog.String("role", role),
		slog.String("previous_session_id", replaced),
		slog.String("session_id", claimant))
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

// handoverPending is what a pass of previous's handover record of role to successor does when it
// copies nothing because the known-session bucket holds no record of previous (passPending) and
// does not finish the record (runTakeoverPass's setBack). It tells successor that the handover is
// pending (handoverPendingNotice, through cfg.publishDeadLetter) whether or not any message of
// previous waits, so the notice says nothing of what previous was sent; the stream stores it at
// the first such pass and drops each later one as a duplicate. at is the pass's time, which the
// notice is issued at, and endsAt the record's end, which it names. Where previous's own subject
// holds a message the pass would copy (handoverUnread), it also logs handoverPendingLine at ERROR,
// naming endsAt, and counts it (cfg.handoversPending), at every such pass, so a claim that named
// a session never sent anything, or an id no session had, or one whose subject holds only
// messages no pass copies, pages nobody. A check that runs out of its time
// (handoverMailCheckWindow) before it answers is logged and counted as one that found mail, its
// mail_check saying it did not finish, since the part of the subject it did not read can hold
// mail. A notice the stream did not store, and a read that failed otherwise, is the error, for
// the next pass to try again; the line is logged and counted whether the notice stored or not.
func handoverPending(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord, successor string, at, endsAt time.Time) error {
	notice, msgID := handoverPendingNotice(record.Previous, successor, at, endsAt)
	var told error
	if err := cfg.publishDeadLetter(ctx, notice.Topic, notice, msgID); err != nil {
		told = fmt.Errorf("tell %s that the handover of %s's messages is pending: %w", successor, record.Previous, err)
	}
	check, cancel := clock.WithShownTimeout(cfg.clk(), ctx, handoverMailCheckWindow)
	unread, err := handoverUnread(check, cfg, record)
	// The check's own deadline ended it where its context ended and the pass's did not.
	unfinished := err != nil && check.Err() != nil && ctx.Err() == nil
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

// handoverUnread reports whether the replaced session of record, a handover record, holds on its
// own agent subject a message a pass of record would copy, read from where such a pass starts
// (floorStart): past the floor of that session's consumer, else past the floor recorded when that
// consumer was deleted, else from the subject's first message, without waiting for the record's
// own start (takeoverStart), which a set-back pass resets. Each message is judged by the rule a
// pass copies by (takenMessage): a direct message to the session, or a role message stored within
// its keep window before the record's base time (takeoverBase) or later. It reads on to the first
// such message or the subject's end, past the scan bound a pass copies within (keptScanBound), and
// keeps no place between passes: mail behind any number of messages no pass copies pages at every
// pending pass, and a read that stopped at a bound would page for none of it, or, counted as mail,
// page for a subject that holds none. Its caller bounds it (handoverMailCheckWindow).
func handoverUnread(ctx context.Context, cfg listenerDeliveryHandlerConfig, record bus.TakeoverRecord) (bool, error) {
	next, _, err := floorStart(ctx, cfg, record.Previous)
	if err != nil {
		return false, err
	}
	agent := contracts.LegacyAgentSubject(record.Previous)
	base := takeoverBase(record)
	stall := cfg.takeoverFaults.faults().mailCheckRead
	for {
		if stall != nil {
			if err := stall(ctx, record.Previous); err != nil {
				return false, err
			}
		}
		message, err := cfg.client.NextStoredMessage(ctx, agent, next)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("read %s after %d: %w", agent, next, err)
		}
		if _, kind := takenMessage(message, record, true, base); kind != takenNone {
			return true, nil
		}
		next = message.Sequence + 1
	}
}

// handoverPendingNotice is the message a pending handover pass of previous to successor tells
// successor by (handoverPending), issued at at, the pass's time, and the message id it is
// published under. Like a kept copy's dead letter (keptRoleDeadLetter), it is a stored envelope
// from source envoy on successor's own agent subject, with no source_session, so successor's host
// shows it as a message from Envoy. Its dedupe key and its message id are both
// envoy.handover-pending.<previous>.<successor>, so the stream holds one notice for each pair
// however many passes and listeners send it within its duplicate window, and its event id and
// source event id are that key's (keyedEventID). Its text says the handover is pending and why,
// that any message previous did not read waits until a known-session record shows both sessions
// register as one principal, and when the handover record ends: endsAt, the record's base time
// plus its life (runTakeoverPass), in UTC, after which no pass hands anything over. It reads the
// same whether or not any message waits, and names no message, sender, count or summary: an
// absent record gives successor no access to what previous was sent, nor to whether it was sent
// anything.
func handoverPendingNotice(previous, successor string, at, endsAt time.Time) (contracts.Envelope, string) {
	key := "envoy.handover-pending." + previous + "." + successor
	text := strings.Join([]string{
		"The handover to you of the messages of session " + previous + " is pending.",
		"Envoy has no record of the principal that " + previous + " registered as, so Envoy cannot confirm that you and " + previous + " are the same principal.",
		"Any message that " + previous + " did not read waits. Envoy hands such messages to you only when a record of " + previous + " shows that you and " + previous + " are the same principal.",
		"The record of this handover ends at " + endsAt.UTC().Format(time.RFC3339) + ". After it ends, Envoy hands you no message of " + previous + ".",
	}, "\n")
	eventID := keyedEventID(key)
	return contracts.Envelope{
		EventID:        eventID,
		Source:         "envoy",
		SourceEventID:  eventID,
		Topic:          contracts.LegacyAgentSubject(successor),
		DedupeKey:      key,
		IssuedAt:       at.UnixMilli(),
		PayloadSummary: "The handover to you of the messages of session " + previous + " is pending.",
		Payload:        text,
		TraceID:        id.New(),
	}, key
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

func messageToSession(frame roleFrame, session string) bool {
	topic, err := fieldText("topic", frame.topic)
	return err == nil && topic != "" && slices.Contains(contracts.TopicForms(topic), contracts.LegacyAgentSubject(session))
}

func handOverDirectFrame(ctx context.Context, cfg listenerDeliveryHandlerConfig, previous, successor string, frame roleFrame, seq uint64) error {
	item := frame.envelope()
	handed := item
	handed.Topic = contracts.LegacyAgentSubject(successor)
	handed.DedupeKey = takenFrameDedupeKey(item.DedupeKey, seq)
	if handed.EventID == "" {
		handed.EventID = handedOverEventID(previous, seq)
	}
	msgID := handedOverMsgID(successor, handed.EventID)
	if _, err := publishPastInProcess(ctx, cfg.clk(), func() (bus.StoredAck, error) {
		return cfg.keepPublish(ctx, handed.Topic, handed, msgID, bus.Keep{})
	}); err != nil {
		return fmt.Errorf("hand %s's message %s over to %s: %w", previous, handed.EventID, successor, err)
	}
	return nil
}

func handedOverMsgID(successor, eventID string) string {
	return contracts.LegacyAgentSubject(successor) + ":handover:" + eventID
}

func handedOverEventID(previous string, seq uint64) string {
	sum := sha256.Sum256([]byte("handover:" + previous + ":" + strconv.FormatUint(seq, 10)))
	return hex.EncodeToString(sum[:16])
}
