package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// errSendRefused is the send route's answer to a send that is refused before anything acts on it. The endpoint
// sends_resolve answers bad_request with the same words, or unavailable where the route answers 503.
type errSendRefused struct {
	status     int
	outcome    requestOutcome
	text       string
	fields     []string
	code       string
	retryAfter bool
}

func (e *errSendRefused) Error() string { return e.text }

// taskSubagentRefusal refuses a send from or to a task subagent's address, unless it is a plain direct agent
// message. It stands apart from sendRefusal since the route answers it before its refusals of the session that
// the caller speaks for, of the role and of the message.
func taskSubagentRefusal(sourceSession, targetSession string, plain bool) error {
	if plain || !isTaskSubagentAddress(strings.TrimSpace(sourceSession)) && !isTaskSubagentAddress(targetSession) {
		return nil
	}
	return &errSendRefused{status: http.StatusForbidden, outcome: outcomeCapabilityRefused, text: "task subagent addresses are only for plain direct agent messages"}
}

// sendRefusal is why item, which goes out on subject under msgID, is refused before anything acts on it or reads
// its target. The send route and the endpoint sends_resolve both ask it, and each asks sendProjectRefusal,
// taskSubagentRefusal and blankSenderRefusal by itself, in this order. A refusal that the route alone asks lets
// Dispatch hand off a send that the route would refuse.
//
// ofCaller is the route's refusal of its caller, or nil. For the source dispatch it says only that the caller may
// not write as Dispatch, since the check of the source is left out then. It is answered in its place among the
// others, since that place decides which of two refusals a caller reads: one that may not write as Dispatch is
// told so, and not that its sender is forged.
func sendRefusal(d *listenerDeps, item contracts.Envelope, subject, msgID string, ofCaller error) error {
	invalid := func(text string, fields ...string) error {
		return &errSendRefused{status: http.StatusBadRequest, outcome: outcomeInvalidRequest, text: text, fields: fields}
	}
	if item.Source != "dispatch" || ofCaller == nil {
		if refusal, field := routeSourceRefusal(d.client, item.Source, item.SourceSession, subject); refusal != "" {
			return invalid(refusal, field)
		}
	}
	if err := item.ValidateSend(); err != nil {
		return invalid(err.Error())
	}
	if ofCaller != nil {
		return ofCaller
	}
	if item.Source != "dispatch" {
		if refusal := publisherSourceRefusal(item.Source); refusal != "" {
			return invalid(refusal, "source")
		}
	}
	return d.firstCopyTooLarge(item, msgID)
}

func (rec *requestRecord) refuseSend(w http.ResponseWriter, err error) {
	var refused *errSendRefused
	if errors.As(err, &refused) {
		if refused.retryAfter {
			w.Header().Set("Retry-After", "1")
		}
		if refused.code != "" {
			rec.refuseWith(w, refused.status, refused.outcome, listenerwire.APIError{Code: refused.code, Error: refused.text, Expected: refused.fields})
			return
		}
		rec.refuse(w, refused.status, refused.outcome, refused.text, refused.fields...)
		return
	}
	rec.refuseBusUnavailable(w, err)
}

type sendTarget struct {
	soughtSession
	sessionID string
	hasEntry  bool
	alias     bool
	judged    sessionVerdict
	repeat    *keyedRepeat
}

func readDispatchTarget(ctx context.Context, d *listenerDeps, sessionID string, bound time.Duration, project *string) (sendTarget, error) {
	readEntry, read := liveSessionEntry, d.sessions.Refresh
	if project != nil {
		readEntry, read = readSessionEntry, d.sessions.RefreshFromLeader
	}
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, bound)
	defer cancel()
	entry, state, err := readEntry(ctx, d.clk(), d.sessions, sessionID, bound, notGone, read)
	away := d.recipientOf(ctx, sessionID, entry, err)
	if away.path == onNewPath {
		sought, err := d.soughtAway(ctx, nil, sessionID, entry, state, err, away)
		target := sendTarget{soughtSession: sought, sessionID: sessionID}
		return target, target.readErr(err)
	}
	target := sendTargetOf(d, sessionID, entry, state, err)
	target.away = away
	if errors.Is(err, bus.ErrRefused) {
		return target, err
	}
	if errors.Is(err, nats.ErrKeyNotFound) && target.recordErr == nil && !target.recorded && !d.known.BucketMissing() {
		target.known, target.recorded, target.recordErr = d.known.Read(ctx, sessionID)
	}
	return target, target.readErr(err)
}

func (t sendTarget) readErr(err error) error {
	if t.recordErr != nil {
		return fmt.Errorf("read the known-session record of session %s: %w", t.sessionID, t.recordErr)
	}
	return err
}

func sendTargetOf(d *listenerDeps, sessionID string, entry session.SessionEntry, state session.State, entryErr error) sendTarget {
	target := sendTarget{soughtSession: soughtSession{entry: entry, state: state}, sessionID: sessionID, hasEntry: entryErr == nil}
	if errors.Is(entryErr, nats.ErrKeyNotFound) {
		target.known, target.recorded, target.recordErr = d.known.Lookup(sessionID)
	}
	return target
}

func (t sendTarget) namesProjects() bool {
	return t.hasEntry || t.onNewPath() && t.away.entry.SessionID != ""
}

func (t sendTarget) mayHaveAnotherReader() bool {
	return t.away.end != t.sessionID && (t.away.end != "" || t.away.err != nil)
}

func (t sendTarget) verdict(address, payload string) forwardVerdict {
	if t.hasEntry {
		return deliveryModeVerdict(address, t.entry, payload)
	}
	return recordDeliveryModeVerdict(address, t.known, payload)
}

func (t *sendTarget) judgeEntry(ctx context.Context, logger *logging.Logger, probe relayProber) (probed bool) {
	heard, err := relayUnprobed, error(nil)
	if probed = t.entry.Delivery == session.DeliveryConsumer; probed {
		heard, err = probe(ctx)
	}
	if heard == relayFailed {
		logger.Warn("listener connection probe did not complete; the session counts as connected",
			slog.String("session_id", t.sessionID), slog.String("error", err.Error()))
	}
	t.judged = judgeSession(sessionReading{standing: true, heard: heard, modeless: len(t.entry.Capabilities) == 0, alias: t.alias})
	return probed
}

func (t *sendTarget) connection(ctx context.Context, d *listenerDeps, logger *logging.Logger, connectedOnly bool) string {
	if t.hasEntry {
		t.judgeEntry(ctx, logger, d.probeOf(t.sessionID))
	}
	if connectedOnly && !t.judged.connected() {
		return sessionStateStopped
	}
	return cmp.Or(t.judged.state(), sessionStateConnected)
}

type relayProber func(ctx context.Context) (relayProbe, error)

func (d *listenerDeps) probeOf(sessionID string) relayProber {
	return func(ctx context.Context) (relayProbe, error) {
		return probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, sessionID)
	}
}

var errSendAnswered = errors.New("the send is answered")

func sendAnswered(answered bool) error {
	if answered {
		return errSendAnswered
	}
	return nil
}

type sendDuty struct {
	address       string
	subject       string
	item          contracts.Envelope
	connectedOnly bool
	probe         relayProber
	handOff       func(context.Context) (handed bool, repeat *keyedRepeat, err error)
}

type sendDecision struct {
	outcome  string
	refusal  string
	wakeOwed bool
}

func decideSend(ctx context.Context, d *listenerDeps, target *sendTarget, duty sendDuty) (sendDecision, error) {
	if target.repeat == nil {
		refuses, err := d.refusesPost(ctx, *target, duty.subject, duty.item)
		if err != nil {
			return sendDecision{}, err
		}
		if refuses {
			return sendDecision{outcome: listenerwire.DispatchOutcomeRefused, refusal: listenerwire.NoLoginForPost}, nil
		}
	}
	var decision sendDecision
	if !target.hasEntry {
		heard, probeErr := relayUnprobed, error(nil)
		if target.recorded && !target.onNewPath() {
			heard, probeErr = duty.probe(ctx)
		}
		target.judged = judgeSession(sessionReading{heard: heard, undeclared: !listenerwire.DeclaresDeliveryMode(target.known.Capabilities)})
		if target.judged == sessionUnread {
			return sendDecision{}, &sessionUnreadError{sessionID: duty.address, err: probeErr}
		}
		if target.onNewPath() && target.away.runs {
			target.judged = sessionConnected
		}
		if target.judged == sessionStopped {
			if duty.connectedOnly && target.repeat == nil && target.recorded && target.away.err != nil {
				return sendDecision{}, target.away.err
			}
			stopped, err := decideStopped(ctx, d, target, duty)
			if err != nil || stopped.outcome != "" {
				return stopped, err
			}
			decision = stopped
		}
	}
	if verdict := target.verdict(duty.address, duty.item.Payload); target.repeat == nil && verdict.refusal != "" {
		decision.outcome, decision.refusal = listenerwire.DispatchOutcomeRefused, verdict.refusal
	}
	return decision, nil
}

func decideStopped(ctx context.Context, d *listenerDeps, target *sendTarget, duty sendDuty) (sendDecision, error) {
	if target.repeat == nil && duty.handOff != nil && target.away.path == onOldPath {
		handed, repeat, err := duty.handOff(ctx)
		if err != nil {
			return sendDecision{}, err
		}
		if handed {
			return sendDecision{outcome: listenerwire.DispatchOutcomeHandedOff}, nil
		}
		target.repeat = repeat
	}
	if target.repeat != nil {
		return sendDecision{wakeOwed: target.repeat.handoff == nil}, nil
	}
	if !target.recorded && target.away.path == pathNotKnown {
		return sendDecision{}, target.away.err
	}
	if !target.recorded {
		return sendDecision{outcome: listenerwire.DispatchOutcomeUnknown, wakeOwed: true}, nil
	}
	if refusal := d.client.UndeployedRefusal(ctx, duty.subject); refusal != nil {
		return sendDecision{}, refusal
	}
	return sendDecision{wakeOwed: true}, nil
}

func directSendReceiver(
	ctx context.Context, d *listenerDeps, logger *logging.Logger, target sendTarget, item contracts.Envelope,
	send *listenerwire.DirectSend, connectedOnly bool, until time.Time,
) (epoch, streamID string) {
	if send == nil || item.Source != "dispatch" || item.Role != "" || connectedOnly ||
		!target.hasEntry || !sessionIsLive(target.state) || !receivesFirstHandling(target.entry) ||
		!bus.FirstHandlingEpoch(target.entry.Epoch) || !bus.FirstHandlingKey(send.MessageID) || send.Attempt <= 0 {
		return "", ""
	}
	window, cancel := d.clk().WithDeadline(ctx, until)
	defer cancel()
	ctx, _ = clock.WithShownDeadline(window)
	current, found, err := d.sessions.StoredByWriter(ctx, target.sessionID)
	if err == nil && found && current.Epoch == target.entry.Epoch && receivesFirstHandling(current) {
		if streamID, err = d.client.StreamID(ctx); err == nil {
			return current.Epoch, streamID
		}
	}
	if err != nil {
		logger.Warn("listener could not enroll a direct Send for its first handling",
			slog.String("session_id", target.sessionID), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
	}
	return "", ""
}

func enrollWhileProbing(
	ctx context.Context, d *listenerDeps, logger *logging.Logger, target sendTarget, item contracts.Envelope,
	send *listenerwire.DirectSend, connectedOnly bool, until time.Time,
) (enrolled func() (epoch, streamID string)) {
	var epoch, streamID string
	done := make(chan struct{})
	go func() {
		defer close(done)
		epoch, streamID = directSendReceiver(ctx, d, logger, target, item, send, connectedOnly, until)
	}()
	return func() (string, string) {
		<-done
		return epoch, streamID
	}
}

func receivesFirstHandling(entry session.SessionEntry) bool {
	return entry.Delivery == session.DeliveryConsumer && len(entry.Capabilities) != 0
}

func answeredByRepeat(ctx context.Context, d *listenerDeps, item contracts.Envelope, repeat *keyedRepeat) error {
	switch {
	case repeat == nil:
		return nil
	case repeat.handoff != nil:
		_, answers := storedHandoffRecipient(ctx, d, nil, nil, item, repeat.handoff)
		return sendAnswered(answers)
	}
	return repeat.unread
}

func legionHandOff(d *listenerDeps, sessionID, subject string, item contracts.Envelope, keyed string, read *legionEntryRead) func(context.Context) (bool, *keyedRepeat, error) {
	return func(ctx context.Context) (bool, *keyedRepeat, error) {
		frame, err := frameToStore(sessionID, subject, item)
		if err != nil {
			return false, nil, err
		}
		switch d.privateProjects.handOffVerdict(checkedCopyScope(sessionID, subject, frame)).action {
		case framePass:
		case frameGiveBack:
			return false, nil, errPrivateProjectsUnknown
		default:
			return false, nil, nil
		}
		handed, err := d.handoff.handOffToLegion(ctx, legionHandoffTarget{
			envelope: item, session: sessionID, stampSender: true, checkFinishedBody: d.stampedTooLarge, mustRead: true, read: read, msgID: keyed,
		})
		if err != nil || handed == nil || !handed.ack.Duplicate {
			return handed != nil, nil, err
		}
		repeat, err := handed.repeat(ctx, d.client, true)
		if err != nil {
			return false, nil, &handoffFailed{handoff: handed, err: err}
		}
		return false, repeat, answeredByRepeat(ctx, d, item, repeat)
	}
}
