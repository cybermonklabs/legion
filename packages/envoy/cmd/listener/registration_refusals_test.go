package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A refusal of another route, by the startup gate or the auth middleware that serve every /v1
// route, counts nothing: the writers count the registration route's refusals alone, and the route
// of a path an escaped slash splits differently is another route.
func TestOnlyTheRegistrationRoutesRefusalsAreCounted(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	for _, target := range []string{"/v1/interests/unsubscribe", "/v1/messages/send", "/v1/interests%2Fsubscribe", subscribeRoute} {
		refusals.writeError(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, target, nil), refusal.Unauthorized, http.StatusUnauthorized, "unauthorized")
	}
	counts := refusalCounts(t, chainMetrics(met)(t))
	for cause, count := range counts {
		if want := map[string]int64{refusal.Unauthorized.String(): 1}[cause]; count != want {
			t.Errorf("%s{cause=%q} reads %d after one refusal of the registration route and three of others, want %d", registrationsRefusedMetric, cause, count, want)
		}
	}
}

func (rig *sessionConsumerRig) relaysItsSessions() {
	relayed := func(entry session.SessionEntry) bool { return entry.MachineID == rig.harness.config.machineID }
	looks := &consumerLooks{relayed: relayed, write: func([]relayRecreation) {}}
	looks.relays = func(sessionID string) (bool, relayCancelReason, uint64) {
		_, order, err := rig.harness.sessions.GetOrdered(sessionID)
		if err != nil {
			return false, relayCancelSessionGone, order
		}
		return true, relayCancelUnknown, order
	}
	looks.restarted = func(reason string) { rig.deps.consumers.consumerCounts.restarted(reason) }
	rig.deps.consumers.looks = looks
}

// The repair that follows a registration's entry makes the session's consumer again where the
// stream lost it after the registration's own consumer call: a restart of reason repair. The
// consumer goes the moment the repair has planned, as a delete on another listener takes it, and
// nothing else of the registration counts a restart.
func TestARepairedConsumerIsCountedARepairRestart(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	met := metrics.New()
	rig.deps.consumers.consumerCounts = newSessionConsumerCounts(met)
	rig.relaysItsSessions()
	const sessionID = "ses_repaired_consumer"
	name, _ := bus.SessionConsumerName(sessionID)
	var once sync.Once
	rig.deps.consumers.afterRepairPlan = func() {
		once.Do(func() {
			if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
				t.Errorf("delete the consumer %s the registration made: %v", name, err)
			}
		})
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig.deps.consumers.afterRepairPlan = nil
	rig.requireConsumer(t, sessionID)
	text := chainMetrics(met)(t)
	for labels, count := range seriesOf(t, text, consumerRestartsMetric) {
		want := map[string]float64{`reason="` + consumerRestartRepair + `"`: 1}[labels]
		if count != want {
			t.Errorf("%s{%s} reads %g after the repair, want %g:\n%s", consumerRestartsMetric, labels, count, want, text)
		}
	}
	if got := seriesOf(t, text, consumerRestartsMetric)[`reason="`+consumerRestartRepair+`"`]; got != 1 {
		t.Fatalf("%s serves no repair restart of 1:\n%s", consumerRestartsMetric, text)
	}
}

type errReadContext struct {
	context.Context
	once      sync.Once
	afterRead func()
}

func (c *errReadContext) Err() error {
	err := c.Context.Err()
	c.once.Do(c.afterRead)
	return err
}

func TestAMissingConsumerDiscoveryCannotRestoreAStoppedRelaysGauge(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	counts := newSessionConsumerCounts(met)
	const stopped, genuine = "ses_missing_stopped", "ses_missing_genuine"
	counts.foundNone(context.Background(), stopped)
	counts.foundNone(context.Background(), genuine)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	read, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unhold := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unhold)
	held := &errReadContext{Context: ctx, afterRead: func() {
		close(read)
		testwait.Receive(t, "the missing discovery's context read to continue", release)
	}}
	relays := &sessionRelays{delivery: &sessionDelivery{consumerCounts: counts}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		relays.looked(held, &relayRun{sessionID: stopped}, bus.SessionConsumerStart{}, bus.ErrSessionConsumerNotFound)
	}()
	testwait.Receive(t, "the discovery to read an uncanceled run", read)
	cancel()
	counts.clear(stopped)
	unhold()
	testwait.Receive(t, "the stopped missing discovery to return", done)
	requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: 2})
	counts.clear(genuine)
	requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0})
}
