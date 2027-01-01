package main

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// errSendRefused is the send route's answer to a send that is refused before anything acts on it. The endpoint
// sends_resolve answers bad_request with the same words.
type errSendRefused struct {
	status  int
	outcome requestOutcome
	text    string
	fields  []string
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
// taskSubagentRefusal and blankSenderRefusal by itself, in this order. A refusal that only one of the two asks lets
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
}

func readDispatchTarget(ctx context.Context, d *listenerDeps, sessionID string, bound time.Duration, project *string) (sendTarget, error) {
	readEntry, read := liveSessionEntry, d.sessions.Refresh
	if project != nil {
		readEntry, read = readSessionEntry, d.sessions.RefreshFromLeader
	}
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, bound)
	defer cancel()
	entry, state, err := readEntry(ctx, d.clk(), d.sessions, sessionID, bound, notGone, read)
	target, recordErr := sendTargetOf(d, sessionID, entry, state, err)
	if errors.Is(err, bus.ErrRefused) {
		return target, err
	}
	if errors.Is(err, nats.ErrKeyNotFound) && recordErr == nil && !target.recorded && !d.known.BucketMissing() {
		target.known, target.recorded, recordErr = d.known.Read(ctx, sessionID)
	}
	if recordErr != nil {
		return target, fmt.Errorf("read the known-session record of session %s: %w", sessionID, recordErr)
	}
	return target, err
}

func sendTargetOf(d *listenerDeps, sessionID string, entry session.SessionEntry, state session.State, entryErr error) (target sendTarget, recordErr error) {
	target = sendTarget{soughtSession: soughtSession{entry: entry, state: state}, sessionID: sessionID, hasEntry: entryErr == nil}
	if errors.Is(entryErr, nats.ErrKeyNotFound) {
		target.known, target.recorded, recordErr = d.known.Lookup(sessionID)
	}
	return target, recordErr
}

func (t sendTarget) verdict(address, payload string) forwardVerdict {
	if t.hasEntry {
		return deliveryModeVerdict(address, t.entry, payload)
	}
	return stoppedDeliveryModeVerdict(address, t.known, payload)
}

func (t sendTarget) connection(ctx context.Context, d *listenerDeps, logger *logging.Logger) string {
	if t.hasEntry && t.entry.Delivery == session.DeliveryConsumer {
		switch {
		case !probeSessionConnection(ctx, d.clk(), d.client, t.sessionID, logger):
			return sessionStateStopped
		case !t.alias && len(t.entry.Capabilities) == 0:
			return sessionStateNoReceiver
		}
		return sessionStateConnected
	}
	if t.hasEntry && !t.alias {
		return sessionStateConnected
	}
	return sessionStateStopped
}

type sendDuty struct {
	address string
	subject string
	payload string
	hold    *privateHold
	read    *legionEntryRead
	handOff func(context.Context) (bool, error)
}

type sendDecision struct {
	outcome  string
	refusal  string
	wakeOwed bool
}

func decideSend(ctx context.Context, d *listenerDeps, target *sendTarget, duty sendDuty) (sendDecision, error) {
	var decision sendDecision
	if !target.hasEntry {
		if duty.handOff != nil {
			handed, err := duty.handOff(ctx)
			if err != nil {
				return sendDecision{}, err
			}
			if handed {
				return sendDecision{outcome: listenerwire.DispatchOutcomeHandedOff}, nil
			}
		}
		var needsList bool
		if target.soughtSession, needsList = target.withAgent(*duty.read, duty.hold); needsList {
			return sendDecision{}, errPrivateProjectsUnknown
		}
		if !target.recorded {
			return sendDecision{outcome: listenerwire.DispatchOutcomeUnknown, wakeOwed: true}, nil
		}
		if refusal := d.client.UndeployedRefusal(ctx, duty.subject); refusal != nil {
			return sendDecision{}, refusal
		}
		decision.wakeOwed = true
	}
	if verdict := target.verdict(duty.address, duty.payload); verdict.refusal != "" {
		decision.outcome, decision.refusal = listenerwire.DispatchOutcomeRefused, verdict.refusal
	}
	return decision, nil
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

func receivesFirstHandling(entry session.SessionEntry) bool {
	return entry.Delivery == session.DeliveryConsumer && len(entry.Capabilities) != 0
}

func legionHandOff(d *listenerDeps, sessionID, subject string, item contracts.Envelope, read *legionEntryRead) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		data, err := json.Marshal(item)
		if err != nil {
			return false, fmt.Errorf("encode the message to %s: %w", sessionID, err)
		}
		frame, _ := copyrules.ReadStoredFrame(subject, data)
		switch d.privateProjects.handOffVerdict(checkedCopyScope(sessionID, subject, frame)).action {
		case framePass:
		case frameGiveBack:
			return false, errPrivateProjectsUnknown
		default:
			return false, nil
		}
		handed, err := d.handoff.handOffToLegion(ctx, legionHandoffTarget{
			envelope: item, session: sessionID, stampSender: true, checkFinishedBody: d.stampedTooLarge, mustRead: true, read: read,
		})
		return handed != nil, err
	}
}
