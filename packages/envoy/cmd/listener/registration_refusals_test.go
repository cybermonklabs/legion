package main

import (
	"context"
	"go/constant"
	"go/token"
	"go/types"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

var architectureDoc = filepath.Join("..", "..", "docs", "architecture.md")

const (
	refusalCausesBegin = "<!-- registration-refusal-causes:begin -->"
	refusalCausesEnd   = "<!-- registration-refusal-causes:end -->"
)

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
// causes the code can return: each constant of type registrationRefusal the listener's sources
// declare or write, read from those sources, each marked fault-only exactly where the code marks
// it (faultOnlyRefusals). registrationRefusalCauses, the counter's cause labels, holds each of
// them. A cause on one side alone, or one whose marks differ, fails, naming it. Control: a
// constant of the type that neither the docs list nor registrationRefusalCauses names fails on
// both.
func TestTheRefusalCausesAreTheDocsList(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	listed := docsRefusalCauses(t, string(raw))
	causes := refusalCausesOfTheCode(t, checkListenerCode(t, readListenerTexts(t, ".")))
	for cause, at := range causes {
		faultOnly, documented := listed[cause]
		switch {
		case !documented:
			t.Errorf("cause %s, a refusal of the code (%s), is not in the docs list of %s", cause, at, architectureDoc)
		case faultOnly != cause.faultOnly():
			t.Errorf("cause %s is marked fault-only %t in the docs list and %t in the code", cause, faultOnly, cause.faultOnly())
		}
		if !slices.Contains(registrationRefusalCauses, cause) {
			t.Errorf("cause %s, a refusal of the code (%s), is not in registrationRefusalCauses, so %s has no label for it", cause, at, registrationsRefusedMetric)
		}
	}
	for cause := range listed {
		if _, made := causes[cause]; !made {
			t.Errorf("cause %s is in the docs list of %s and is no refusal of the code", cause, architectureDoc)
		}
	}
}

func refusalCausesOfTheCode(t *testing.T, code *listenerCode) map[registrationRefusal]string {
	t.Helper()
	refusal := code.typeName(t, "registrationRefusal").Type()
	causes := map[registrationRefusal]string{}
	add := func(value constant.Value, at token.Pos, what string) {
		if value == nil || value.Kind() != constant.String {
			t.Errorf("UNKNOWN: the value of %s at %s, a refusal cause, cannot be read from the listener's sources", what, code.position(at))
			return
		}
		if cause := registrationRefusal(constant.StringVal(value)); causes[cause] == "" {
			causes[cause] = code.position(at)
		}
	}
	for id, obj := range code.info.Defs {
		if declared, ok := obj.(*types.Const); ok && types.Identical(declared.Type(), refusal) {
			add(declared.Val(), id.Pos(), id.Name)
		}
	}
	for expr, typed := range code.info.Types {
		if typed.Value != nil && types.Identical(typed.Type, refusal) {
			add(typed.Value, expr.Pos(), types.ExprString(expr))
		}
	}
	if len(causes) == 0 {
		t.Fatal("UNKNOWN: the listener's sources hold no constant of type registrationRefusal, so the check compares nothing")
	}
	return causes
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

// A registration's create of a missing consumer that meets the consumer another call created
// first (jetstream.ErrConsumerExists, which runCreate settles by reading the consumer back) made
// no recreation of its own: a session whose relay found its consumer missing leaves that mark,
// and no lost restart counts, as none counts for a registration that found the consumer standing.
// That holds for a create that ends within the registration's grace (sendCreate) and for one that
// lands after the registration answered (land), and for a create whose answer did not come back
// where the read finds the consumer at another start than the create's.
func TestACreateThatFindsAConsumerAnotherCallMadeCountsNoLostRestart(t *testing.T) {
	t.Parallel()
	lostSeries := consumerRestartsMetric + `{reason="` + consumerRestartLost + `"}`
	madeByAnother := func(t *testing.T, rig *sessionConsumerRig, sessionID string) {
		t.Helper()
		if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
			t.Errorf("make %s's consumer as another call: %v", sessionID, err)
		}
	}
	countsOn := func(t *testing.T, rig *sessionConsumerRig, sessionID string) *metrics.Registry {
		t.Helper()
		met := metrics.New()
		counts := newSessionConsumerCounts(met)
		rig.deps.consumers.consumerCounts = counts
		counts.foundNone(context.Background(), sessionID)
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 1})
		return met
	}
	t.Run("within the registration's grace", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		const sessionID = "ses_create_found_made"
		met := countsOn(t, rig, sessionID)
		name, _ := bus.SessionConsumerName(sessionID)
		consumers := rig.deps.consumers.consumers
		var made sync.Once
		consumers.SetCreateFault(func(consumer string) error {
			if consumer != name {
				return nil
			}
			made.Do(func() { madeByAnother(t, rig, sessionID) })
			return jetstream.ErrConsumerExists
		})
		t.Cleanup(func() { consumers.SetCreateFault(nil) })
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		rig.requireConsumer(t, sessionID)
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, lostSeries: 0})
	})
	t.Run("an unanswered create that finds the consumer at another start", func(t *testing.T) {
		t.Parallel()
		rig := newSessionConsumerRig(t)
		const sessionID = "ses_create_found_made_elsewhere"
		met := countsOn(t, rig, sessionID)
		fixed := rig.store(t, contracts.LegacyAgentSubject(sessionID))
		elsewhere := rig.store(t, contracts.LegacyAgentSubject(sessionID))
		name, _ := bus.SessionConsumerName(sessionID)
		consumers := rig.deps.consumers.consumers
		var made sync.Once
		consumers.SetCreateFault(func(consumer string) error {
			if consumer != name {
				return nil
			}
			made.Do(func() {
				if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, elsewhere); err != nil {
					t.Errorf("make %s's consumer at %d as another call: %v", sessionID, elsewhere, err)
				}
			})
			return context.DeadlineExceeded
		})
		t.Cleanup(func() { consumers.SetCreateFault(nil) })
		answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		if answer.Delivery == nil || answer.Delivery.ConsumerStart != elsewhere || elsewhere == fixed {
			t.Fatalf("the registration answered %s; want consumer_start %d, the start of the consumer another call made, not the fixed %d", answer.raw, elsewhere, fixed)
		}
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, lostSeries: 0})
	})
	t.Run("after the registration answered", func(t *testing.T) {
		t.Parallel()
		rig, clock, _, start := heldCreateRig(t)
		const sessionID = "ses_create_found_made_late"
		met := countsOn(t, rig, sessionID)
		landed := make(chan struct{}, 1)
		rig.deps.consumers.afterLand = func(landedID string) {
			if landedID == sessionID {
				landed <- struct{}{}
			}
		}
		held := holdCreates(t, rig, sessionID, jetstream.ErrConsumerExists)
		answers := make(chan *httptest.ResponseRecorder, 1)
		registerInBackground(rig, sessionID, answers)
		testwait.Receive(t, "the registration's create to reach the hub", held.entered)
		clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
		clock.Advance(consumerCreateGrace)
		decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
		madeByAnother(t, rig, sessionID)
		held.let()
		testwait.Receive(t, "the create's landing", landed)
		rig.requireConsumer(t, sessionID)
		requireCounts(t, met, outcomeCounts{sessionsWithoutConsumerMetric: 0, lostSeries: 0})
	})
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
