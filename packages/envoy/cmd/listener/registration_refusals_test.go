package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// architectureDoc is packages/envoy/docs/architecture.md, from this package's directory.
var architectureDoc = filepath.Join("..", "..", "docs", "architecture.md")

// The markers around docs/architecture.md's list of registration refusal causes.
const (
	refusalCausesBegin = "<!-- registration-refusal-causes:begin -->"
	refusalCausesEnd   = "<!-- registration-refusal-causes:end -->"
)

// docsRefusalCauses is the list between the markers of doc: each item's cause, the first
// backquoted word of a line that opens "- `", and whether the item ends "; fault-only".
func docsRefusalCauses(t *testing.T, doc string) map[registrationRefusal]bool {
	t.Helper()
	_, rest, begun := strings.Cut(doc, refusalCausesBegin)
	list, _, ended := strings.Cut(rest, refusalCausesEnd)
	if !begun || !ended {
		t.Fatalf("%s holds no list between %s and %s", architectureDoc, refusalCausesBegin, refusalCausesEnd)
	}
	listed := map[registrationRefusal]bool{}
	for line := range strings.Lines(list) {
		item, isItem := strings.CutPrefix(line, "- `")
		if !isItem {
			continue
		}
		name, _, closed := strings.Cut(item, "`")
		if !closed {
			t.Fatalf("the docs list's item %q names no cause in backquotes", strings.TrimSpace(line))
		}
		cause := registrationRefusal(name)
		if _, twice := listed[cause]; twice {
			t.Errorf("the docs list names %s twice", cause)
		}
		listed[cause] = strings.HasSuffix(strings.TrimSpace(line), "; fault-only")
	}
	return listed
}

// The list docs/architecture.md's "Registration refusals" holds between its markers is the
// causes the code names (registrationRefusalCauses), each marked fault-only exactly where the code
// marks it (faultOnlyRefusals): a cause on one side alone, or one whose marks differ, fails,
// naming it.
func TestTheRefusalCausesAreTheDocsList(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	listed := docsRefusalCauses(t, string(raw))
	for _, cause := range registrationRefusalCauses {
		faultOnly, documented := listed[cause]
		switch {
		case !documented:
			t.Errorf("cause %s is in the code and not in the docs list of %s", cause, architectureDoc)
		case faultOnly != cause.faultOnly():
			t.Errorf("cause %s is marked fault-only %t in the docs list and %t in the code", cause, faultOnly, cause.faultOnly())
		}
	}
	for cause := range listed {
		if !slices.Contains(registrationRefusalCauses, cause) {
			t.Errorf("cause %s is in the docs list of %s and not in the code", cause, architectureDoc)
		}
	}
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

// errReadContext holds the first Err after it has read the run's state. Cancellation can then
// happen before restartFailed uses that reading, without relying on a scheduler window.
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
	// served is the gauge, the count of finds and the lost restarts as met serves them.
	served := func() (without, missing, lost float64) {
		text := chainMetrics(met)(t)
		return seriesOf(t, text, sessionsWithoutConsumerMetric)[""], seriesOf(t, text, consumerMissingMetric)[""],
			seriesOf(t, text, consumerRestartsMetric)[`reason="`+consumerRestartLost+`"`]
	}
	if without, missing, _ := served(); without != 1 || missing != 2 {
		t.Fatalf("after the stopped relay's find the listener counts %g sessions without a consumer and %g finds, want 1 and 2", without, missing)
	}
	counts.registered(stopped, true)
	if without, _, lost := served(); without != 1 || lost != 0 {
		t.Fatalf("after the stopped session's registration the listener counts %g sessions without a consumer and %g lost restarts, want 1 and 0", without, lost)
	}
	counts.registered(genuine, true)
	if without, _, lost := served(); without != 0 || lost != 1 {
		t.Fatalf("after the genuine session's registration the listener counts %g sessions without a consumer and %g lost restarts, want 0 and 1", without, lost)
	}
}
