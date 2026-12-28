package main

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func (d *listenerDeps) initRegistrationMemory(machineID string) {
	if d.consumers == nil {
		return
	}
	d.consumers.registrationWatch.Do(func() {
		d.sessions.OnChange(func(change session.Change) {
			entry, err := d.sessions.Get(change.SessionID)
			if err != nil || entry.MachineID != machineID {
				d.consumers.registrations.mark(change.SessionID)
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

func (d *listenerDeps) registerUnchanged(ctx context.Context, machineID string, body listenerwire.SubscribeRequest, requested, projects []string, brokerToken bool, principal, keyThumbprint string, admission session.Admission, hold *edgeTopicHold, notice *registrationGap) (registeredSession, *deliveryRefusal, error) {
	m := d.consumers
	if m == nil {
		return registeredSession{}, nil, nil
	}
	lockCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, m.registrationCallBudgetOr())
	unlock, err := m.locks.lockWithin(lockCtx, body.SessionID)
	cancel()
	if err != nil {
		return registeredSession{}, m.lockRefused(body.SessionID, err), nil
	}
	defer unlock()
	kept, generation := m.registrations.get(body.SessionID)
	if kept == nil || !m.bindingHeld() || !admission.Holds(projects, keyThumbprint) || !kept.sameRequest(body) || kept.resumesAnotherStream(body) ||
		kept.machineID != machineID || kept.principal != principal || !slices.Equal(kept.projects, projects) || kept.brokerToken != brokerToken || m.grantRefused() {
		return registeredSession{}, nil, nil
	}
	entry, state := d.sessions.Lookup(body.SessionID)
	if state != session.Live || entry.MachineID != machineID {
		return registeredSession{}, nil, nil
	}
	row, revision, found := d.registry.CachedWithRevision(body.SessionID)
	if !found || revision != kept.registered.rowRevision || row.Stopped || row.MachineID != machineID {
		return registeredSession{}, nil, nil
	}
	plan, err := d.registry.PlanInterest(ctx, body.SessionID, requested)
	if err != nil {
		return registeredSession{}, nil, nil
	}
	plan, dropped, err := hold.holdPlan(ctx, plan)
	if err != nil {
		return registeredSession{}, nil, nil
	}
	plan, leftOut := planWithoutLeftOut(body.SessionID, plan)
	if !slices.Equal(plan.Topics, kept.registered.plan.Topics) || !slices.Equal(plan.Roles, kept.registered.plan.Roles) ||
		!slices.Equal(plan.LeftOut, kept.registered.plan.LeftOut) || !slices.EqualFunc(leftOut, kept.registered.leftOut, filterLeftOut.equal) {
		return registeredSession{}, nil, nil
	}
	if !maps.Equal(kept.uncaptured, m.heldUncaptured(body.SessionID, requested, plan)) {
		return registeredSession{}, nil, nil
	}
	registered := kept.registered
	registered.row, registered.plan = row, plan
	registered.dropped, registered.leftOut = dropped, leftOut
	registered.unchanged = true
	registered.epochChanged, registered.returning = false, false
	registered.uncaptured = kept.uncaptured
	registered.delivery.heard = m.mark()
	registered.delivery.floor = relayConsumerFloor{}
	retained := registered.entry
	retained.ToldResumeGap = entry.ToldResumeGap
	registered.delivery.toldResume = m.heldResumeGap(body, kept, entry.ToldResumeGap)
	if held := m.heldStream.Load(); held != nil && registered.delivery.answer != nil && held.streamID == registered.delivery.answer.StreamID {
		registered.delivery.streamFirst = held.firstSeq
	}
	if registered.delivery.toldResume != nil {
		answer := *registered.delivery.answer
		gap := true
		answer.Gap = &gap
		registered.delivery.answer = &answer
		notice.found()
	}
	entry = sessionEntryFromSubscribe(body, machineID, registered.delivery, projects, brokerToken, retained)
	entry.AdmissionToken = id.New()
	written, registeredAt, lost, err := d.sessions.PutAt(ctx, body.SessionID, entry, registered.entryRevision,
		sentSeries(d.checkCounters.Registrations, "path", "unchanged"))
	if lost || err != nil {
		m.registrations.mark(body.SessionID)
		if err != nil {
			return registered, nil, &sessionEntryWriteError{cause: err}
		}
		notice.withdrawn()
		return registeredSession{}, nil, nil
	}
	notice.recordedOver(registered.delivery.toldResume, retained.ToldResumeGap, written)
	registered.registeredAt = registeredAt
	m.registrations.written(body.SessionID, generation, written)
	return registered, nil, nil
}

func (k *keptRegistration) resumesAnotherStream(body listenerwire.SubscribeRequest) bool {
	resume := subscribeDelivery(body).Resume
	if resume == nil || resume.StreamID == "" {
		return false
	}
	answer := k.registered.delivery.answer
	return answer == nil || resume.StreamID != answer.StreamID
}

func (m *sessionDelivery) heldResumeGap(body listenerwire.SubscribeRequest, kept *keptRegistration, told *session.ToldResumePoint) *session.ToldResumePoint {
	resume := subscribeDelivery(body).Resume
	answer := kept.registered.delivery.answer
	if resume == nil || resume.Seq == nil || answer == nil || resume.StreamID != answer.StreamID {
		return nil
	}
	held := m.heldStream.Load()
	point := session.ToldResumePoint{StreamID: resume.StreamID, Seq: *resume.Seq}
	if held == nil || held.streamID != point.StreamID || m.expiryRelays().frontTold(body, point, told) ||
		!m.expiryRelays().frontGap(body.SessionID, point.StreamID, point.Seq, held.firstSeq, confirmedGap(body)) {
		return nil
	}
	return &point
}

func (m *sessionDelivery) heldUncaptured(sessionID string, requested []string, plan store.InterestPlan) map[string]struct{} {
	var uncaptured map[string]struct{}
	for _, topic := range requested {
		if plannedOut(sessionID, topic, plan) {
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

func (d *listenerDeps) answerFloor(ctx context.Context, body listenerwire.SubscribeRequest, registered registeredSession, answer *listenerwire.SubscribeResponse) {
	if !subscribeDelivery(body).WantsFloor || answer.Delivery == nil {
		return
	}
	floor := registered.delivery.ackFloor
	if registered.unchanged {
		m := d.consumers
		readCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, m.registrationCallBudgetOr())
		defer cancel()
		streamID, _, settled, found, err := m.consumers.SettledPosition(readCtx, body.SessionID)
		if err != nil {
			m.logger.Warn("listener could not read the floor that a heartbeat asked for; it is answered without one",
				slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
		}
		if err != nil || !found || streamID != answer.Delivery.StreamID {
			return
		}
		floor = settled
	} else if registered.delivery.creating {
		return
	}
	delivery := *answer.Delivery
	delivery.AckFloor = &floor
	answer.Delivery = &delivery
}

func (d *listenerDeps) keepRegistration(body listenerwire.SubscribeRequest, projects []string, brokerToken bool, principal, machineID string, generation uint64, registered registeredSession, uncaptured map[string]struct{}) {
	if !d.consumers.bindingHeld() {
		return
	}
	if body.Delivery != nil {
		delivery := *body.Delivery
		delivery.Resume, delivery.ConfirmedGap = nil, nil
		body.Delivery = &delivery
	}
	if registered.delivery.answer != nil {
		answer := *registered.delivery.answer
		gap := false
		answer.Gap = &gap
		registered.delivery.answer = &answer
	}
	registered.delivery.warnings = nil
	for topic := range uncaptured {
		if plannedOut(body.SessionID, topic, registered.plan) {
			delete(uncaptured, topic)
		}
	}
	if len(registered.plan.LeftOut) != 0 {
		registered.plan.LeftOut = slices.DeleteFunc(slices.Clone(registered.plan.LeftOut), func(topic string) bool {
			return !slices.Contains(body.Topics, topic)
		})
		registered.leftOut = slices.DeleteFunc(slices.Clone(registered.leftOut), func(left filterLeftOut) bool {
			return !slices.Contains(body.Topics, left.topic)
		})
	}
	d.consumers.registrations.finish(body.SessionID, generation, &keptRegistration{
		body: body, principal: principal, projects: projects, brokerToken: brokerToken, machineID: machineID,
		registered: registered, uncaptured: uncaptured,
	})
}

func registrationLogLevel(unchanged bool) slog.Level {
	if unchanged {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

func logRegistration(logger *logging.Logger, body listenerwire.SubscribeRequest, unchanged bool) {
	logger.LogEvent(registrationLogLevel(unchanged), "listener subscribe", slog.String("session_id", body.SessionID), slog.Any("topics", body.Topics), slog.Int("port", body.Port), slog.Bool("self_subscribed", body.SelfSubscribed), slog.String("dir", body.Dir), slog.String("plugin", body.Plugin), slog.String("plugin_version", body.PluginVersion), slog.String("host", body.Host), slog.String("machine_label", body.MachineLabel), slog.String("client_instance_id", body.ClientInstanceID))
}
