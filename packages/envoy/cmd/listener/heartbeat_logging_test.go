package main

// The log lines an unchanged heartbeat writes, read at Info as the listener's one logger writes
// them, and the edge listener the heartbeat rows register at.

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
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAnUnchangedHeartbeatLogsNoInfoLine reads the listener's log at Info, its routes' lines and
// its stores' (the interest and role claim registry's, the session registry's and the
// known-session store's, which main hands the same logger, store.WithLogger), each into a buffer
// the race detector reads safely (logtest.Buffer). A full registration writes its one Info line,
// listener subscribe; an unchanged heartbeat writes no Info line about its session in three rows: a
// plain heartbeat, a heartbeat whose renewal loses its compare-and-swap to a claim another process
// of the session landed under it (the registration route's line of the renewal it dropped), and a
// heartbeat on an edge listener whose role claim view cannot be served, so its release of the roles
// of other projects scans the role bucket (the registration route's line of that scan). Each row
// requires its heartbeat to take the unchanged path by registerBody's two oracles, and that the
// event its row is about happened: the renewal's one conditional update lost to the claim that
// now stands, and the scan's read of the role bucket on the wire.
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

// heartbeatLogs are the two logs of one listener a row reads: its routes' (the delivery harness's,
// listenerDeliveryHarness.logs) and its stores', each at Info.
type heartbeatLogs struct {
	routes, stores *logtest.Buffer
}

// mark is where each log ends now.
func (l heartbeatLogs) mark() [2]int { return [2]int{l.routes.Len(), l.stores.Len()} }

// infoSince is every line the logs took past from that is written at Info and names sessionID.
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

// storesLogged is what a listener's stores are opened with so each writes its lines at Info into
// logs, as main hands them its one logger (logging.Logger.Slog).
func storesLogged(logs io.Writer) causeRigConfig {
	logger := logging.NewWithWriter("test", logs).Slog()
	return causeRigConfig{
		storeOptions:   []store.OpenOption{store.WithLogger(logger)},
		sessionOptions: []session.SessionRegistryOption{session.WithSessionLogger(logger)},
		knownOptions:   []session.KnownSessionsOption{session.WithKnownSessionLogger(logger)},
	}
}

// requireOneSubscribeLine fails the row unless logs took, past from, exactly one Info line naming
// sessionID, the registration's own listener subscribe.
func requireOneSubscribeLine(t *testing.T, logs heartbeatLogs, from [2]int, sessionID, what string) {
	t.Helper()
	lines := logs.infoSince(from, sessionID)
	if len(lines) != 1 || !strings.Contains(lines[0], `"msg":"listener subscribe"`) {
		t.Errorf("%s of %s wrote the Info lines %q, want its one listener subscribe line", what, sessionID, lines)
	}
}

// requireNoInfoLine fails the row unless logs took, past from, no Info line naming sessionID.
func requireNoInfoLine(t *testing.T, logs heartbeatLogs, from [2]int, sessionID, what string) {
	t.Helper()
	if lines := logs.infoSince(from, sessionID); len(lines) > 0 {
		t.Errorf("%s of %s wrote the Info lines %q, want none: an unchanged heartbeat writes no Info line on any path it runs", what, sessionID, lines)
	}
}

// logsRowPlain is the row of a plain heartbeat, and of the full registration before it.
func logsRowPlain(t *testing.T) {
	stores := &logtest.Buffer{}
	c := newCauseCase(t, storesLogged(stores))
	logs := heartbeatLogs{routes: c.a.harness.logs, stores: stores}
	s := newCauseSession(t, "logs_plain", "notifications.team.logs")
	from := logs.mark()
	c.register(t, s, "the first registration", wantFullPath)
	requireOneSubscribeLine(t, logs, from, s.id, "the first registration")
	awaitPulled(t, c.a.consumers, []string{s.id})
	for _, what := range []string{"the heartbeat that finds the session kept", "the heartbeat after it"} {
		from = logs.mark()
		c.register(t, s, what, wantUnchangedPath)
		requireNoInfoLine(t, logs, from, s.id, what)
	}
}

// logsRowRenewalRaced is the row of a heartbeat whose renewal of the session's claim loses its one
// conditional update to a claim another process of the session landed after the renewal read the
// record (racingRoleClaimUpdate), which the renewal drops (store.Registry.renewRoleClaim).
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
	c.keep(t, s)

	winner := lapsedClaimAt(s.id, secondProcess, time.Now())
	winner.ClaimedAt, winner.RenewedAt = time.Now().UnixMilli(), time.Now().UnixMilli()
	record, err := json.Marshal(winner)
	if err != nil {
		t.Fatalf("encode the claim that wins the race: %v", err)
	}
	racing := &racingRoleClaimUpdate{KeyValue: roleKV}
	// The hook runs inside the renewal's bucket call, on bus.BoundedOn's goroutine, so a failure
	// there is reported and the call goes on.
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

// TestARenewalRefusedAsSupersededLogsTheStandingClaimsEpochOnBothPaths reads the line the
// registration route writes of each renewal it was refused as superseded, which both paths write
// from the one LogEvent call, at the path's level. The session's process holds a role whose claim
// carries epoch E, and each registration states E-1 for it. On the full path the answer refuses
// the role superseded, and exactly one Info line says so, carrying the epoch the registration
// stated (stated_holder_epoch, E-1) and the epoch of the claim that refused it (holder_epoch, E).
// On the unchanged path the answer still refuses it, and no Info line names the session: that
// path writes the line at Debug (registrationLogLevel), which this logger does not keep.
func TestARenewalRefusedAsSupersededLogsTheStandingClaimsEpochOnBothPaths(t *testing.T) {
	t.Parallel()
	const role = "heartbeat-logs-superseded"
	stores := &logtest.Buffer{}
	c := newCauseCase(t, storesLogged(stores))
	logs := heartbeatLogs{routes: c.a.harness.logs, stores: stores}
	s := newCauseSession(t, "logs_superseded", "notifications.team.logs")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	claim, err := json.Marshal(map[string]string{"session_id": s.id, "role": role, "client_instance_id": holdingProcess})
	if err != nil {
		t.Fatal(err)
	}
	c.a.postOK(t, "/v1/roles/set", string(claim))
	standing := epochLeaderClaim(t, c.a.harness.registry, role)
	if standing.HolderSessionID != s.id || standing.ClientInstanceID != holdingProcess || standing.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s's process %s at an epoch above 1, so the row tests nothing", standing, role, s.id, holdingProcess)
	}
	stated := standing.HolderEpoch() - 1
	s.body = s.body.with("holder_epochs", map[string]uint64{role: stated})
	superseded := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}

	from := logs.mark()
	what := fmt.Sprintf("the full registration stating epoch %d for %s", stated, role)
	answer := c.register(t, s, what, wantFullPath)
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v", what, refusals, superseded)
	}
	type refusalLine struct {
		Msg         string  `json:"msg"`
		Stated      *uint64 `json:"stated_holder_epoch"`
		HolderEpoch *uint64 `json:"holder_epoch"`
	}
	var refused []refusalLine
	lines := logs.infoSince(from, s.id)
	for _, line := range lines {
		var fields refusalLine
		if json.Unmarshal([]byte(line), &fields) == nil && fields.Msg == supersededRenewalLine {
			refused = append(refused, fields)
		}
	}
	if len(refused) != 1 || refused[0].Stated == nil || *refused[0].Stated != stated || refused[0].HolderEpoch == nil || *refused[0].HolderEpoch != standing.HolderEpoch() {
		t.Errorf("%s wrote the Info lines %q, want exactly one %q carrying stated_holder_epoch %d and holder_epoch %d, the epoch of the claim that refused it",
			what, lines, supersededRenewalLine, stated, standing.HolderEpoch())
	}

	from = logs.mark()
	what = fmt.Sprintf("the unchanged heartbeat stating epoch %d for %s", stated, role)
	answer = c.register(t, s, what, wantUnchangedPath)
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v", what, refusals, superseded)
	}
	requireNoInfoLine(t, logs, from, s.id, what)
}

// logsRowEdgeScan is the row of a heartbeat on an edge listener whose role claim view cannot be
// served (refuseRoleClaimView), so the release of the session's claims of roles of other projects
// that every edge registration runs falls back to a scan of the role bucket
// (store.Registry.ReleaseRefusedRoleClaims). The scan reads the bucket through a consumer of its
// own, whose create the row's wire reads.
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
	requireOneSubscribeLine(t, logs, from, s.id, "the first registration at the edge")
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

// newEdgeHeartbeatRig is an edge listener serving PRIV (newEdgeRigServingOn) on the server at url,
// with what the heartbeat rows read of it: its known-session store, opened as main opens one, its
// own productionCheckCounters, read through the registry it answers, and its stores' lines at Info
// in stores. One that owns keeps its machine's durable binding, which an edge rig takes as it is
// built; one that does not gives it back at once, before any session registers.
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

// edgeRegistration sends s's body as its registration through rig's whole stack under token, and
// requires want of it by registerBody's two oracles, the registration counter by path on met and
// the CONSUMER.INFO of s's consumer the wire carried while it ran. It answers the registration's
// answer and the wire's log length when the registration began.
func edgeRegistration(t *testing.T, rig *edgeRig, met *metrics.Registry, wire *causeWire, s *causeSession, token, what string, want causeWant) (subscribeAnswer, int) {
	t.Helper()
	body := s.encoded(t, s.body)
	return registerOnWire(t, wire, rig.sessionConsumerRig, met, s, what, want, func() *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", body)
	})
}
