package main

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"slices"

	"github.com/sjawhar/envoy/internal/clock"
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

func (d *listenerDeps) registerUnchanged(ctx context.Context, machineID string, body listenerwire.SubscribeRequest, requested, projects []string, brokerToken bool, principal string, admission session.Admission, hold *edgeTopicHold, notice *registrationGap) (registeredSession, *deliveryRefusal, error) {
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
	if kept == nil || !m.bindingHeld() || !admission.Holds(projects) || !kept.sameRequest(body) || kept.resumesAnotherStream(body) ||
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
	// The kept registration's floor is a read of the consumer as it stood then; this heartbeat read
	// none, so it offers the relay none (sessionRelays.floorOffered).
	registered.delivery.floor = relayConsumerFloor{}
	// The told point the write keeps is the one the session's entry holds now, which an earlier
	// unchanged heartbeat may have recorded, and not the kept full registration's.
	retained := registered.entry
	retained.ToldResumeGap = entry.ToldResumeGap
	registered.delivery.toldResume = m.heldResumeGap(body, kept, entry.ToldResumeGap)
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

// heldResumeGap is the resume point whose gap an unchanged heartbeat of body tells, nil for none.
// It judges the point as consumerFor judges a full registration's against that registration's read
// of the stream, but against the stream's identity and first sequence this listener holds
// (sessionDelivery.heldStream), which the presence observer's read every presenceInterval keeps,
// so the heartbeat sends no read: the point names the stream the kept answer names and the held
// identity, the sequence after it is below the held first sequence, and told, the point the
// session's entry records as told already, is another point. When the stream's first sequence
// rises above a point's next sequence after the last such read, the point is told at the first
// heartbeat after the next read.
func (m *sessionDelivery) heldResumeGap(body listenerwire.SubscribeRequest, kept *keptRegistration, told *session.ToldResumePoint) *session.ToldResumePoint {
	resume := subscribeDelivery(body).Resume
	answer := kept.registered.delivery.answer
	if resume == nil || resume.Seq == nil || answer == nil || resume.StreamID != answer.StreamID || *resume.Seq == math.MaxUint64 {
		return nil
	}
	held := m.heldStream.Load()
	point := session.ToldResumePoint{StreamID: resume.StreamID, Seq: *resume.Seq}
	if held == nil || held.streamID != point.StreamID || point.Seq+1 >= held.firstSeq || (told != nil && *told == point) {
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

func (d *listenerDeps) keepRegistration(body listenerwire.SubscribeRequest, projects []string, brokerToken bool, principal, machineID string, generation uint64, registered registeredSession, uncaptured map[string]struct{}) {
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
