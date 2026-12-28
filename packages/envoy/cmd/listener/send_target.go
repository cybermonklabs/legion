package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

type sendTarget struct {
	sessionID string
	entry     session.SessionEntry
	state     session.State
	hasEntry  bool
	known     session.KnownSession
	recorded  bool
	alias     bool
}

func readSendTarget(ctx context.Context, d *listenerDeps, sessionID string, bound time.Duration, accept func(session.State) bool) (sendTarget, error) {
	entry, state, err := liveSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, d.sessions.Refresh)
	target, _ := sendTargetOf(d, sessionID, entry, state, err)
	return target, err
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
	target = sendTarget{sessionID: sessionID, entry: entry, state: state, hasEntry: entryErr == nil}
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
	handOff func(context.Context) (bool, error)
}

type sendDecision struct {
	outcome  string
	refusal  string
	wakeOwed bool
}

func decideSend(ctx context.Context, d *listenerDeps, target sendTarget, duty sendDuty) (sendDecision, error) {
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

func directSendReceiver(ctx context.Context, d *listenerDeps, target sendTarget, item contracts.Envelope, send *listenerwire.DirectSend, connectedOnly bool) (epoch, streamID string) {
	if send == nil || item.Source != "dispatch" || item.Role != "" || connectedOnly ||
		!target.hasEntry || !sessionIsLive(target.state) || !receivesFirstHandling(target.entry) ||
		!bus.FirstHandlingEpoch(target.entry.Epoch) || !bus.FirstHandlingKey(send.MessageID) || send.Attempt <= 0 {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, directSendProofWriteBudget)
	defer cancel()
	current, found, err := d.sessions.StoredByWriter(ctx, target.sessionID)
	if err != nil || !found || current.Epoch != target.entry.Epoch || !receivesFirstHandling(current) {
		return "", ""
	}
	id, err := d.client.StreamID(ctx)
	if err != nil {
		return "", ""
	}
	return current.Epoch, id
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
		switch d.privateProjects.handOffVerdict(copyScopeOf(sessionID, subject, subject, data)).action {
		case framePass:
		case frameGiveBack:
			return false, errPrivateProjectsUnknown
		default:
			return false, nil
		}
		handed, err := d.handoff.handOffToLegion(ctx, legionHandoffTarget{
			envelope: item, session: sessionID, stampSender: true, read: read,
		})
		return handed != nil, err
	}
}
