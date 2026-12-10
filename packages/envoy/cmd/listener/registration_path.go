package main

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// initRegistrationMemory observes leaves even when no relay is running. A callback reads the
// current entry rather than trusting the order in which concurrent change notifications arrive.
func (d *listenerDeps) initRegistrationMemory(machineID string) {
	if d.consumers == nil {
		return
	}
	d.consumers.registrationWatch.Do(func() {
		d.sessions.OnChange(func(sessionID string) {
			entry, err := d.sessions.Get(sessionID)
			if err != nil || entry.MachineID != machineID {
				d.consumers.registrations.mark(sessionID, causeEntryWrittenByAnother)
			}
		})
	})
}

func (m *sessionDelivery) bindingHeld() bool {
	if m == nil {
		return false
	}
	relay, ok := m.relay.(*sessionRelays)
	return ok && relay.owned.Load()
}

// registerUnchanged decides and writes under the same session lock as a full registration.
// Every return releases it, before renewals, the final principal fence or a full-path fallback.
func (d *listenerDeps) registerUnchanged(ctx context.Context, machineID string, body listenerwire.SubscribeRequest, requested, projects []string, principal string, admission session.Admission, hold *edgeTopicHold) (registeredSession, error) {
	m := d.consumers
	if m == nil {
		return registeredSession{}, nil
	}
	unlock := m.locks.lock(body.SessionID)
	defer unlock()
	kept, generation := m.registrations.get(body.SessionID)
	if kept == nil || !m.bindingHeld() || !admission.Holds() || !kept.sameRequest(body) ||
		kept.machineID != machineID || kept.principal != principal || !slices.Equal(kept.projects, projects) || m.grantRefused() {
		return registeredSession{}, nil
	}
	entry, state := d.sessions.Lookup(body.SessionID)
	if state != session.Live || entry.MachineID != machineID {
		return registeredSession{}, nil
	}
	row, revision, found := d.registry.CachedWithRevision(body.SessionID)
	if !found || revision != kept.registered.rowRevision || row.Stopped || row.MachineID != machineID {
		return registeredSession{}, nil
	}
	plan, err := d.registry.PlanInterest(ctx, body.SessionID, requested)
	if err != nil {
		return registeredSession{}, nil
	}
	plan, dropped, err := hold.holdPlan(ctx, plan)
	if err != nil {
		return registeredSession{}, nil
	}
	plan, leftOut := planWithoutLeftOut(body.SessionID, plan)
	if !slices.Equal(plan.Topics, kept.registered.plan.Topics) || !slices.Equal(plan.Roles, kept.registered.plan.Roles) ||
		!slices.Equal(plan.LeftOut, kept.registered.plan.LeftOut) || !slices.EqualFunc(leftOut, kept.registered.leftOut, func(a, b filterLeftOut) bool {
		return a.topic == b.topic && a.merged == b.merged && slices.Equal(a.mates, b.mates)
	}) {
		return registeredSession{}, nil
	}
	if !maps.Equal(kept.uncaptured, m.heldUncaptured(body.SessionID, requested, plan)) {
		return registeredSession{}, nil
	}
	registered := kept.registered
	registered.row, registered.plan = row, plan
	registered.dropped, registered.leftOut = dropped, leftOut
	registered.unchanged = true
	registered.epochChanged, registered.returning = false, false
	registered.uncaptured = kept.uncaptured
	registered.delivery.heard = m.mark()
	// Rebuild the known fields from the body and carry only the retained entry's gap and unknown
	// keys, without merging onto the cache or reading the bucket.
	entry = sessionEntryFromSubscribe(body, machineID, registered.delivery, projects, registered.entry)
	// PLANT 1 of c-real-sessions (never merged): the unchanged path writes no session entry and
	// answers as if it had, counted as the write it did not send.
	d.checkCounters.Registrations.Inc([2]string{"path", "unchanged"})
	written, lost, err := registered.entryRevision, false, error(nil)
	if lost || err != nil {
		m.registrations.mark(body.SessionID, causeEntryWrittenByAnother)
		if err != nil {
			return registered, &sessionEntryWriteError{cause: err}
		}
		return registeredSession{}, nil
	}
	m.registrations.written(body.SessionID, generation, written)
	return registered, nil
}

// heldUncaptured uses the response's private-topic and left-out rules, with only the deployed
// subjects already held by this listener. It never asks the stream for another read.
func (m *sessionDelivery) heldUncaptured(sessionID string, requested []string, plan store.InterestPlan) map[string]struct{} {
	var uncaptured map[string]struct{}
	for _, topic := range requested {
		if bus.ReachesPrivateStreamSubject(sessionID, topic, plan.Roles) || slices.Contains(plan.LeftOut, topic) {
			continue
		}
		if m.stream.ReachesNoSession(topic) && !m.stream.DeployedStreamCaptures(topic) {
			if uncaptured == nil {
				uncaptured = make(map[string]struct{})
			}
			uncaptured[topic] = struct{}{}
		}
	}
	return uncaptured
}

func (d *listenerDeps) keepRegistration(body listenerwire.SubscribeRequest, projects []string, principal, machineID string, generation uint64, registered registeredSession, uncaptured map[string]struct{}) {
	if !d.consumers.bindingHeld() {
		return
	}
	if body.Delivery != nil {
		delivery := *body.Delivery
		delivery.Resume = nil
		body.Delivery = &delivery
	}
	if registered.delivery.answer != nil {
		answer := *registered.delivery.answer
		gap := false
		answer.Gap = &gap
		registered.delivery.answer = &answer
	}
	for topic := range uncaptured {
		if bus.ReachesPrivateStreamSubject(body.SessionID, topic, registered.plan.Roles) || slices.Contains(registered.plan.LeftOut, topic) {
			delete(uncaptured, topic)
		}
	}
	// A left-out topic carried only by the old row has now been removed. The next plan over
	// the written row cannot name it, and neither can a second full registration's warning.
	if len(registered.plan.LeftOut) != 0 {
		registered.plan.LeftOut = slices.DeleteFunc(slices.Clone(registered.plan.LeftOut), func(topic string) bool {
			return !slices.Contains(body.Topics, topic)
		})
		registered.leftOut = slices.DeleteFunc(slices.Clone(registered.leftOut), func(left filterLeftOut) bool {
			return !slices.Contains(body.Topics, left.topic)
		})
	}
	d.consumers.registrations.finish(body.SessionID, generation, &keptRegistration{
		body: body, principal: principal, projects: projects, machineID: machineID,
		registered: registered, uncaptured: uncaptured,
	})
}

func logRegistration(logger *logging.Logger, body listenerwire.SubscribeRequest, unchanged bool) {
	level := slog.LevelInfo
	if unchanged {
		level = slog.LevelDebug
	}
	logger.LogEvent(level, "listener subscribe", slog.String("session_id", body.SessionID), slog.Any("topics", body.Topics), slog.Int("port", body.Port), slog.Bool("self_subscribed", body.SelfSubscribed), slog.String("dir", body.Dir), slog.String("plugin", body.Plugin), slog.String("plugin_version", body.PluginVersion))
}

// stoppedLastSeen takes an entry's heartbeat while it stands, and otherwise the later of the
// remembered heartbeat and known record, whose time can be a later clean stop.
func stoppedLastSeen(sessions *session.SessionRegistry, sessionID string, entry session.SessionEntry, known session.KnownSession) int64 {
	if entry.UpdatedAt != 0 {
		return entry.UpdatedAt
	}
	return max(sessions.LastSeen(sessionID), known.LastSeen)
}
