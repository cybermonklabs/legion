package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// The listener judges the change that its watcher reports and not the entry that stands when the
// report comes, so an entry that went and is back already counts as gone. Where the listener writes
// the entry again before its watcher has reported another listener's delete, its copy can go from
// the old entry to the new one with no departure, and then only the end of the trust has the
// consumer read again.
func (d *listenerDeps) initRegistrationMemory(machineID string) {
	if d.consumers == nil {
		return
	}
	d.consumers.registrationWatch.Do(func() {
		d.sessions.OnChange(func(change session.Change) {
			if change.Entry == nil || change.Entry.MachineID != machineID {
				d.consumers.registrations.forget(change.SessionID)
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

const trustEndedReadWait = time.Second

// The listener makes the reads that a full registration needs only while the request has 2 seconds
// left, 1 for the reads and 1 for the writes after them, so a heartbeat that waited long for the
// session's lock still renews the session's entry. With less time left it logs a WARN line, the
// heartbeat takes the unchanged path, and the next heartbeat tries again, so where every heartbeat
// has less than 2 seconds left the trust does not end.
//
// A hub that answers these reads but refuses, or does not finish in time, a write that the
// registration needs refuses the heartbeat. Then each later heartbeat takes the full path until one
// succeeds, and a session whose heartbeats are refused meanwhile can lapse, where the entry write
// of the unchanged path alone would have kept it live.
//
// The entry's write keeps the rest of the request's 3.5 seconds (sendRequestBudget), and a hub that
// does not answer is asked for at most one read of the interest row and one of the consumer for
// each session in a heartbeat's 90 seconds.
func (d *listenerDeps) hubAnswers(ctx context.Context, budgetEnds time.Time, sessionID string) bool {
	m := d.consumers
	wait := sendRequestBound(trustEndedReadWait)
	if left := budgetEnds.Sub(d.clk().Now()); left < wait+knownRecordWriteBound() {
		m.logger.Warn("listener keeps a registration past the end of its trust: the request has too little time left for the reads that a full registration needs; the session's next heartbeat reads again",
			slog.String("session_id", sessionID), slog.Int64("left_ms", left.Milliseconds()))
		return false
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, wait)
	defer cancel()
	for _, needed := range []struct {
		store string
		read  func() error
	}{
		{"the cutover marker", func() error { return m.consumers.OpenMarker(ctx) }},
		{"the stream", func() error {
			_, _, _, err := m.consumers.StreamIDAndSequences(ctx)
			return err
		}},
		{"the session's interest row", func() error {
			_, _, err := d.registry.RefreshAtLeader(ctx, sessionID)
			return err
		}},
		{"the session's consumer", func() error {
			_, err := m.consumers.Info(ctx, sessionID)
			return err
		}},
	} {
		if err := needed.read(); err != nil && (ctx.Err() != nil || unanswered(err) || clusterUnavailable(err) || errors.Is(err, context.DeadlineExceeded)) {
			m.logger.Warn("listener keeps a registration past the end of its trust: the hub did not answer a read that a full registration needs; the session's next heartbeat reads again",
				slog.String("session_id", sessionID), slog.String("store", needed.store), slog.String("error", err.Error()))
			return false
		}
	}
	return true
}

// The unchanged path itself needs the session's entry and its known-session record, so a hub that
// is silent on either refuses the heartbeat on both paths, and the listener reads neither in
// hubAnswers.
func (d *listenerDeps) registerUnchanged(ctx context.Context, budgetEnds time.Time, machineID string, body listenerwire.SubscribeRequest, requested []string, projects session.TokenProjects, brokerToken bool, principal, keyThumbprint string, admission session.Admission, hold *edgeTopicHold, notice *registrationGap) (registeredSession, *deliveryRefusal, error) {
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
	if kept == nil || !m.bindingHeld() || !admission.Holds(projects, brokerToken, keyThumbprint) || !kept.sameRequest(body) || kept.resumesAnotherStream(body) ||
		kept.machineID != machineID || kept.principal != principal || !kept.projects.Same(projects) || kept.brokerToken != brokerToken || m.grantRefused() {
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
	if !kept.trusted(m.clk().Now()) && d.hubAnswers(ctx, budgetEnds, body.SessionID) {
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
	entry.AdmissionToken = session.NewAdmissionToken(principal, keyThumbprint)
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

// Where only the repair of a change that came during the registration fails, the heartbeat can
// still be answered `200`, and the listener does not keep that registration.
func (d *listenerDeps) keepRegistration(body listenerwire.SubscribeRequest, projects session.TokenProjects, brokerToken bool, principal, machineID string, generation uint64, registered registeredSession, uncaptured map[string]struct{}) {
	if !d.consumers.bindingHeld() || !d.consumers.registrations.meet(body.SessionID, generation, registered.delivery.made) {
		return
	}
	body.HolderEpochs = nil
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
		registered: registered, uncaptured: uncaptured, fullAt: d.consumers.clk().Now(),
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
