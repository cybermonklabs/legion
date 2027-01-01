package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var architectureDoc = filepath.Join("..", "..", "docs", "architecture.md")

const (
	refusalCausesBegin = "<!-- registration-refusal-causes:begin -->"
	refusalCausesEnd   = "<!-- registration-refusal-causes:end -->"
)

func docsRefusalCauses(t *testing.T, doc string) map[string]bool {
	t.Helper()
	_, rest, begun := strings.Cut(doc, refusalCausesBegin)
	list, _, ended := strings.Cut(rest, refusalCausesEnd)
	if !begun || !ended {
		t.Fatalf("%s holds no list between %s and %s", architectureDoc, refusalCausesBegin, refusalCausesEnd)
	}
	listed := map[string]bool{}
	for line := range strings.Lines(list) {
		item, isItem := strings.CutPrefix(line, "- `")
		if !isItem {
			continue
		}
		cause, _, closed := strings.Cut(item, "`")
		if !closed {
			t.Fatalf("the docs list's item %q names no cause in backquotes", strings.TrimSpace(line))
		}
		if _, twice := listed[cause]; twice {
			t.Errorf("the docs list names %s twice", cause)
		}
		listed[cause] = strings.HasSuffix(strings.TrimSpace(line), "; fault-only")
	}
	return listed
}

// The list docs/architecture.md's "Registration refusals" holds between its markers is
// refusal.Causes and other, the cause labels of envoy_registrations_refused_total. Each is marked
// fault-only exactly where the code marks it (refusal.Cause.FaultOnly), so other is not. A cause on
// one side alone, or one whose marks differ, fails, naming it. Control: the docs list with a cause
// of refusal.Causes left out fails, naming that cause.
func TestTheRefusalCausesAreTheDocsList(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	causes := refusal.Causes()
	labels := map[string]bool{metrics.Other: false}
	for _, cause := range causes {
		labels[cause.String()] = cause.FaultOnly()
	}
	listed := docsRefusalCauses(t, string(raw))
	for _, differs := range refusalCausesDiffer(listed, labels) {
		t.Error(differs)
	}
	t.Run("control", func(t *testing.T) {
		t.Parallel()
		left := causes[len(causes)-1].String()
		without := maps.Clone(listed)
		delete(without, left)
		differs := refusalCausesDiffer(without, labels)
		if !slices.ContainsFunc(differs, func(line string) bool { return strings.Contains(line, "cause "+left+",") }) {
			t.Errorf("the docs list with %s left out failed nothing that names it: %q", left, differs)
		}
	})
}

func refusalCausesDiffer(listed, labels map[string]bool) []string {
	var differs []string
	for cause, faultOnly := range labels {
		marked, documented := listed[cause]
		switch {
		case !documented:
			differs = append(differs, fmt.Sprintf("cause %s, a label of %s, is not in the docs list of %s", cause, registrationsRefusedMetric, architectureDoc))
		case marked != faultOnly:
			differs = append(differs, fmt.Sprintf("cause %s is marked fault-only %t in the docs list and %t in the code", cause, marked, faultOnly))
		}
	}
	for cause := range listed {
		if _, labelled := labels[cause]; !labelled {
			differs = append(differs, fmt.Sprintf("cause %s is in the docs list of %s and is no label of %s", cause, architectureDoc, registrationsRefusedMetric))
		}
	}
	return differs
}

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
