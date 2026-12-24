package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnUnchangedHeartbeatLogsNoInfoLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a plain heartbeat", logsRowPlain},
		{"a renewal that loses its compare-and-swap to a claim landed under it", logsRowRenewalRaced},
		{"an edge listener whose role claim view cannot be served", logsRowEdgeScan},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

type heartbeatLogs struct {
	routes, stores *logtest.Buffer
}

func (l heartbeatLogs) mark() [2]int { return [2]int{l.routes.Len(), l.stores.Len()} }

func (l heartbeatLogs) infoSince(from [2]int, sessionID string) []string {
	var lines []string
	for index, logs := range []*logtest.Buffer{l.routes, l.stores} {
		for line := range strings.Lines(logs.String()[from[index]:]) {
			var fields struct {
				Level     string `json:"level"`
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal([]byte(line), &fields) == nil && fields.Level == slog.LevelInfo.String() && fields.SessionID == sessionID {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

func storesLogged(logs io.Writer) causeRigConfig {
	logger := logging.NewWithWriter("test", logs).Slog()
	return causeRigConfig{
		storeOptions:   []store.OpenOption{store.WithLogger(logger)},
		sessionOptions: []session.SessionRegistryOption{session.WithSessionLogger(logger)},
		knownOptions:   []session.KnownSessionsOption{session.WithKnownSessionLogger(logger)},
	}
}

// relayStartLine opens the Info line a session's relay writes each time it starts to pull the
// session's consumer (sessionRelays.relayNATS).
const relayStartLine = `"msg":"session relay started`

// awaitRelayStart waits until logs took, past from, the start line of sessionID's relay, and
// answers every Info line naming sessionID they took past from by then. The relay writes that line
// on its own goroutine, before or after the registration that starts it answers, so a read at the
// answer finds it in one order and not in the other, and in the other a later window takes it.
func awaitRelayStart(t *testing.T, logs heartbeatLogs, from [2]int, sessionID string) []string {
	t.Helper()
	return testwait.Until(t, "the relay of "+sessionID+" to write its start line", func() ([]string, bool) {
		lines := logs.infoSince(from, sessionID)
		return lines, slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, relayStartLine) })
	})
}

// requireFullRegistrationLines fails the row unless logs took, past from, exactly two Info lines
// naming sessionID: the registration's own listener subscribe, and the start line of the relay it
// starts (awaitRelayStart).
func requireFullRegistrationLines(t *testing.T, logs heartbeatLogs, from [2]int, sessionID, what string) {
	t.Helper()
	lines := awaitRelayStart(t, logs, from, sessionID)
	subscribe := slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, `"msg":"listener subscribe"`) })
	if len(lines) != 2 || !subscribe {
		t.Errorf("%s of %s wrote the Info lines %q, want its one listener subscribe line and its relay's one start line", what, sessionID, lines)
	}
}

func requireNoInfoLine(t *testing.T, logs heartbeatLogs, from [2]int, sessionID, what string) {
	t.Helper()
	if lines := logs.infoSince(from, sessionID); len(lines) > 0 {
		t.Errorf("%s of %s wrote the Info lines %q, want none: an unchanged heartbeat writes no Info line on any path it runs", what, sessionID, lines)
	}
}

func logsRowPlain(t *testing.T) {
	stores := &logtest.Buffer{}
	c := newCauseCase(t, storesLogged(stores))
	logs := heartbeatLogs{routes: c.a.harness.logs, stores: stores}
	s := newCauseSession(t, "logs_plain", "notifications.team.logs")
	from := logs.mark()
	c.register(t, s, "the first registration", wantFullPath)
	requireFullRegistrationLines(t, logs, from, s.id, "the first registration")
	awaitPulled(t, c.a.consumers, []string{s.id})
	for _, what := range []string{"the heartbeat that finds the session kept", "the heartbeat after it"} {
		from = logs.mark()
		c.register(t, s, what, wantUnchangedPath)
		requireNoInfoLine(t, logs, from, s.id, what)
	}
}

func logsRowRenewalRaced(t *testing.T) {
	const role = "heartbeat-logs-raced"
	stores := &logtest.Buffer{}
	c := newCauseCase(t, storesLogged(stores))
	logs := heartbeatLogs{routes: c.a.harness.logs, stores: stores}
	registry := c.a.harness.registry
	key := store.RoleClaimKeyOf(role)
	s := newCauseSession(t, "logs_raced", "notifications.team.logs")
	s.body = s.body.with("client_instance_id", holdingProcess)
	roleKV := registryRoleKV(t, registry)
	seeded, err := json.Marshal(lapsedClaimAt(s.id, holdingProcess, time.Now()))
	if err != nil {
		t.Fatalf("encode the claim of %s: %v", role, err)
	}
	if _, err := roleKV.Put(key, seeded); err != nil {
		t.Fatalf("store the claim of %s: %v", role, err)
	}
	testwait.Until(t, "the claim of "+role+" to reach the role claim view", func() (string, bool) {
		held, err := registry.RolesHeldBy(s.id)
		return fmt.Sprintf("%s holds %v (%v)", s.id, held, err), err == nil && slices.Equal(held, []string{key})
	})
	kept := logs.mark()
	c.keep(t, s)
	awaitRelayStart(t, logs, kept, s.id)

	winner := lapsedClaimAt(s.id, secondProcess, time.Now())
	winner.ClaimedAt, winner.RenewedAt = time.Now().UnixMilli(), time.Now().UnixMilli()
	record, err := json.Marshal(winner)
	if err != nil {
		t.Fatalf("encode the claim that wins the race: %v", err)
	}
	racing := &racingRoleClaimUpdate{KeyValue: roleKV}
	racing.beforeFirstUpdate = func(kv natsgo.KeyValue) {
		if _, err := kv.Put(key, record); err != nil {
			t.Errorf("land the claim that wins the race: %v", err)
		}
	}
	setRegistryRoleKV(t, registry, racing)

	from := logs.mark()
	what := "the heartbeat whose renewal loses its compare-and-swap to a claim landed under it"
	c.register(t, s, what, wantUnchangedPath)
	if racing.updates != 1 {
		t.Fatalf("the plant did not take: the renewal made %d conditional updates, want the one the landed claim beat", racing.updates)
	}
	if stored := storedRoleClaim(t, registry, key); stored.ClientInstanceID != secondProcess {
		t.Fatalf("the plant did not take: the claim of %s names process %q, want the landed claim's %q", role, stored.ClientInstanceID, secondProcess)
	}
	requireNoInfoLine(t, logs, from, s.id, what)
}

func logsRowEdgeScan(t *testing.T) {
	url := testnats.URL(t)
	stores := &logtest.Buffer{}
	rig, met := newEdgeHeartbeatRig(t, url, true, stores)
	logs := heartbeatLogs{routes: rig.harness.logs, stores: stores}
	scanCreate := "$JS.API.CONSUMER.CREATE.KV_" + bus.RoleClaimBucket
	wire := watchCauseWire(t, url, "$JS.API.CONSUMER.INFO.>", scanCreate, scanCreate+".>")
	s := newCauseSession(t, "logs_edge", "notifications.dispatch.issue.PRIV.>")
	token := rig.personToken(s.id, "PRIV")

	from := logs.mark()
	edgeRegistration(t, rig, met, wire, s, token, "the first registration at the edge", wantFullPath)
	requireFullRegistrationLines(t, logs, from, s.id, "the first registration at the edge")
	awaitPulled(t, rig.consumers, []string{s.id})
	edgeRegistration(t, rig, met, wire, s, token, "the heartbeat that finds the session kept", wantUnchangedPath)

	refuseRoleClaimView(t, rig.deps.registry)
	if err := rig.deps.registry.RoleViewErr(); !errors.Is(err, store.ErrRoleViewNotReady) {
		t.Fatalf("the plant did not take: the role claim view refuses with %v, want %v", err, store.ErrRoleViewNotReady)
	}
	from = logs.mark()
	what := "the heartbeat at the edge while the role claim view cannot be served"
	_, window := edgeRegistration(t, rig, met, wire, s, token, what, wantUnchangedPath)
	scans := 0
	for _, subject := range wire.log[window:] {
		if subject == scanCreate || strings.HasPrefix(subject, scanCreate+".") {
			scans++
		}
	}
	if scans == 0 {
		t.Fatalf("the plant did not take: %s created no consumer of the role bucket to scan it", what)
	}
	requireNoInfoLine(t, logs, from, s.id, what)
}

func newEdgeHeartbeatRig(t *testing.T, url string, owns bool, stores io.Writer) (*edgeRig, *metrics.Registry) {
	t.Helper()
	client := relayRigClient(t, url)
	logger := logging.NewWithWriter("test", stores).Slog()
	harness := newListenerDeliveryHarnessWith(t, client, []store.OpenOption{store.WithLogger(logger)}, session.WithSessionLogger(logger))
	consumers := newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil)
	met := metrics.New()
	counters := newProductionCheckCounters(met)
	consumers.deps.checkCounters = counters
	consumers.deps.consumers.checkCounters = counters
	consumers.deps.known = openKnownSessionsOn(t, client.Conn, time.Now, session.WithKnownSessionLogger(logger))
	rig := newEdgeRigServingOn(t, []string{"PRIV"}, relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	if !owns {
		rig.relays.setOwned(false)
	}
	return rig, met
}

func edgeRegistration(t *testing.T, rig *edgeRig, met *metrics.Registry, wire *causeWire, s *causeSession, token, what string, want causeWant) (subscribeAnswer, int) {
	t.Helper()
	body := s.encoded(t, s.body)
	return registerOnWire(t, wire, rig.sessionConsumerRig, met, s, what, want, func() *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
	})
}
