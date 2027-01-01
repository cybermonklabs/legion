package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryFaultOnlyRefusalIsACause(t *testing.T) {
	t.Parallel()
	for _, cause := range faultOnlyRefusals {
		if !slices.Contains(registrationRefusalCauses, cause) {
			t.Errorf("cause %s is marked fault-only and is no cause of registrationRefusalCauses", cause)
		}
	}
}

// A refusal of another route, by the startup gate or the auth middleware that serve every /v1
// route, counts nothing: the writers count the registration route's refusals alone, and the route
// of a path an escaped slash splits differently is another route.
func TestOnlyTheRegistrationRoutesRefusalsAreCounted(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newRegistrationRefusals(met)
	for _, target := range []string{"/v1/interests/unsubscribe", "/v1/messages/send", "/v1/interests%2Fsubscribe", subscribeRoute} {
		refusals.writeError(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, target, nil), refusedUnauthorized, http.StatusUnauthorized, "unauthorized")
	}
	counts := refusalCounts(t, chainMetrics(met)(t))
	for cause, count := range counts {
		if want := map[registrationRefusal]int64{refusedUnauthorized: 1}[cause]; count != want {
			t.Errorf("%s{cause=%q} reads %d after one refusal of the registration route and three of others, want %d", registrationsRefusedMetric, cause, count, want)
		}
	}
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
	relays := &sessionRelays{delivery: &sessionDelivery{consumerCounts: counts}, logger: logging.NewWithWriter("test", &strings.Builder{})}
	done := make(chan relayOutcome, 1)
	go func() {
		_, _, outcome := relays.restartFailed(held, &relayRun{sessionID: stopped}, bus.ErrSessionConsumerNotFound)
		done <- outcome
	}()
	testwait.Receive(t, "restartFailed to read an uncanceled run", read)
	cancel()
	counts.left(stopped)
	unhold()
	if outcome := testwait.Receive(t, "the stopped missing discovery to return", done); outcome != relayEnded {
		t.Fatalf("the stopped restart answered %v, want relayEnded", outcome)
	}
	requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: 2})
	counts.registered(stopped, true)
	requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerRestartsMetric + `{reason="lost"}`: 0})
	counts.registered(genuine, true)
	requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerRestartsMetric + `{reason="lost"}`: 1})
}
