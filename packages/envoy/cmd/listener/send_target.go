package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// sendTarget is the session a send names, as the stores hold it: its entry, or, with no entry that
// the read accepts, its known-session record. alias marks a task subagent's address, whose entry is
// the parent's.
type sendTarget struct {
	sessionID string
	entry     session.SessionEntry
	state     session.State
	hasEntry  bool
	known     session.KnownSession
	recorded  bool
	alias     bool
}

// readSendTarget answers nats.ErrKeyNotFound beside a target with no entry that accept takes. Such a
// target still holds the entry it has, past the gone horizon.
func readSendTarget(ctx context.Context, d *listenerDeps, sessionID string, bound time.Duration, accept func(session.State) bool) (sendTarget, error) {
	entry, state, err := liveSessionEntry(ctx, d.clk(), d.sessions, sessionID, bound, accept, d.sessions.Refresh)
	return sendTargetOf(d, sessionID, entry, state, err)
}

// readDispatchTarget is readSendTarget for the resolve, where Dispatch ends an item for good on an
// answer that is out of date. The cached entry can name a project that the session's token has lost,
// so an item of a private project is judged by the entry that the bucket's leader holds. And while the
// known-session records cannot be read, a session with no entry is an error and not an unknown one.
func readDispatchTarget(ctx context.Context, d *listenerDeps, sessionID string, bound time.Duration, project *string) (sendTarget, error) {
	readEntry, read := liveSessionEntry, d.sessions.Refresh
	if project != nil {
		readEntry, read = readSessionEntry, d.sessions.RefreshFromLeader
	}
	entry, state, err := readEntry(ctx, d.clk(), d.sessions, sessionID, bound, notGone, read)
	target, err := sendTargetOf(d, sessionID, entry, state, err)
	if errors.Is(err, nats.ErrKeyNotFound) && !errors.Is(err, bus.ErrRefused) && !target.recorded && !d.known.Opened() && !d.known.BucketMissing() {
		return target, fmt.Errorf("read the known-session record of session %s: %w", sessionID, session.ErrKnownSessionsUnavailable)
	}
	return target, err
}

func sendTargetOf(d *listenerDeps, sessionID string, entry session.SessionEntry, state session.State, err error) (sendTarget, error) {
	target := sendTarget{sessionID: sessionID, entry: entry, state: state, hasEntry: err == nil}
	if errors.Is(err, nats.ErrKeyNotFound) {
		target.known, target.recorded = d.known.Get(sessionID)
	}
	return target, err
}

func (t sendTarget) verdict(address, payload string) forwardVerdict {
	if t.hasEntry {
		return deliveryModeVerdict(address, t.entry, payload)
	}
	return stoppedDeliveryModeVerdict(address, t.known, payload)
}

// connection probes the session's own connection where a consumer delivers to it, and is one of
// sessionStateConnected, sessionStateNoReceiver and sessionStateStopped.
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

// sendDuty is what a send asks of its target. handOff gives the message to the daemon of a target
// that is a stopped Legion agent, and says whether the daemon has it. It is nil where nothing of the
// message may reach a daemon.
type sendDuty struct {
	address string
	subject string
	payload string
	handOff func(context.Context) (bool, error)
}

// sendDecision is a send's end before its target is probed. outcome is empty where the target's
// connection decides. With wakeOwed the caller reports the agent's wake, whatever the outcome.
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

// directSendReceiver is the receiver epoch and the stream that a direct Send's proof of first
// handling is stored with, both empty for a send whose target can give no such proof. The epoch is
// one that the entry and the bucket's leader agree on: a target that registered again since the
// entry was read has another receiver.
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

// legionHandOff is the hand-off of item to the daemon of the stopped Legion agent that sessionID
// names, for a caller that charges no sender and answers no stored copy.
func legionHandOff(d *listenerDeps, sessionID string, item contracts.Envelope, optedOut bool, read *legionEntryRead) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		handed, err := d.handoff.handOffToLegion(ctx, legionHandoffTarget{
			envelope: item, session: sessionID, stampSender: true, optedOut: optedOut, read: read,
		})
		return handed != nil, err
	}
}
