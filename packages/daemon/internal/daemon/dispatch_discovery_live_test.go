//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const discoveryDurable = "legion-state-events"
const discoveryBaseEnv = "LEGION_E2E_DISCOVERY_BASE_DISPATCH"
const discoveryControlOnlyEnv = "LEGION_E2E_DISCOVERY_CONTROL_ONLY"
const discoveryFirstOnlyEnv = "LEGION_E2E_DISCOVERY_FIRST_PUBLICATION_ONLY"

const discoveryProject = ciphertest.ExchangeProject
const discoveryQuietProject = ciphertest.OtherProject

func TestDispatchDiscoveryLive(t *testing.T) {
	baseBinary := os.Getenv(discoveryBaseEnv)
	if baseBinary == "" {
		t.Skip("scripts/e2e/dispatch-discovery.sh supplies the pinned base Dispatch and its private bus")
	}
	root, natsURL := os.Getenv(testbuild.RootEnv), os.Getenv(liveNATSURLEnv)
	if root == "" || natsURL == "" {
		t.Fatal("the proof requires LEGION_E2E_REPO_ROOT and LEGION_E2E_NATS_URL")
	}
	controlOnly := os.Getenv(discoveryControlOnlyEnv) == "1"
	firstOnly := os.Getenv(discoveryFirstOnlyEnv) == "1"
	t.Run("first-publication", func(t *testing.T) {
		binary := baseBinary
		if !controlOnly {
			binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
		}
		checkFirstDiscoveryPublication(t, root, binary, controlOnly)
	})
	if !firstOnly {
		t.Run("mixed-release", func(t *testing.T) {
			checkMixedDiscovery(t, root, natsURL, baseBinary, controlOnly)
		})
	}
}

func newDiscoveryLive(t *testing.T, root, natsURL, binary, upgradeBinary string, admissionCap int) (discoveryLive, func(string, string, string) *scratchDispatch) {
	t.Helper()
	ca, proxy := newDiscoveryProxy(t)
	workflowOrigin := proxy.workflowOrigin(t)
	broker := ciphertest.NewRig(t)
	listener := startIdleRigListener(t, natsURL, "dispatch-discovery")
	account := writeSecret(t, "dispatch-broker-account", broker.UIToken)
	identity := func() string {
		return writeSecret(t, "daemon-broker-subject", broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "discovery-"+strings.ToLower(randomSuffix(t))))
	}
	start := func(binary, database, roles string) *scratchDispatch {
		return startScratchDispatchOn(t, scratchDispatchOptions{
			root: root, binary: binary, database: database, natsURL: natsURL, log: os.Stderr,
			env: []string{
				"DISPATCH_ROLES=" + roles,
				"DISPATCH_SERVER_URL=" + proxy.origin,
				"DISPATCH_PROOF_ORIGINS=" + workflowOrigin,
				"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account,
				"ENVOY_URL=" + listener.url,
				"DISPATCH_SIGNING_KEY=discovery-live-proof-fixture-key",
			},
		})
	}
	var oldAPI, readAPI *scratchDispatch
	var database string
	if upgradeBinary != "" {
		oldAPI = start(binary, "", "api")
		database = oldAPI.database
		readAPI = start(upgradeBinary, database, "api")
		t.Log("the previous and candidate APIs opened the shared database before starting either intake")
	}
	worker := start(binary, database, "all")
	proxy.route(worker.base, "", "")
	pool, err := pgxpool.New(t.Context(), worker.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	bus := discoveryBusFor(t, natsURL)
	bus.waitAck(0)
	project := newProjectRigOn(t, worker, natsURL, discoveryProject, "acme/widgets", admissionCap)
	scratchProject(t, worker.base, discoveryQuietProject, "acme/widgets")
	var quietIssue scratchIssue
	dispatchCallAs(t, worker.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": discoveryQuietProject, "title": "A project whose daemon never checks in",
		"spec": personHandoverSpec, "force": true,
	}, &quietIssue, asSession)
	if quietIssue.Key == "" {
		t.Fatal("Dispatch did not return the quiet project's issue key")
	}
	requireDiscoveryUnset(t, worker.base, pool)
	project.cfg.DispatchURL = workflowOrigin
	project.cfg.EnvoyURL = listener.url
	return discoveryLive{t: t, project: project, proxy: proxy, bus: bus, pool: pool, oldAPI: oldAPI, readAPI: readAPI, candidate: worker,
		ca: ca, brokerURL: broker.URL, identity: identity, quietIssue: quietIssue.Key}, start
}

func checkFirstDiscoveryPublication(t *testing.T, root, binary string, control bool) {
	_, dispatchNATS := testnats.StartInProcess(t)
	p, _ := newDiscoveryLive(t, root, dispatchNATS, binary, "", 1)
	worker := p.candidate
	if control {
		p.proxy.route(worker.base, worker.base, "")
	} else {
		p.proxy.route(worker.base, "", worker.base)
	}

	_, daemonNATS := testnats.StartInProcess(t)
	publisher := startIdleRigListener(t, daemonNATS, "discovery-publications")
	source := discoveryBusFor(t, daemonNATS)
	p.project.cfg.EnvoyURL = publisher.url
	issue := p.file("The first issue admitted without an address")
	checkIns := holdDiscoveryRequest(t, &p.proxy.checkInGate)
	d, _ := startDiscoveryDaemon(t, p.project.cfg, p.proxy.origin, p.ca, p.brokerURL, p.identity())
	held := testwait.ReceiveWithin(t, 45*time.Second, "the daemon's first HTTPS check-in", "the fixture holds it before forwarding any publication", checkIns.arrived)
	if held.path != discoveryCheckInPath || !held.proved {
		t.Fatalf("first check-in = %s, TLS with DPoP %t", held.path, held.proved)
	}
	first := source.waitFor(0, "the daemon's first identifiable state publication", func(discoveryMessage) bool { return true })
	if first.FirstSeq != 1 {
		t.Fatalf("the first publication starts at daemon sequence %d, want 1", first.FirstSeq)
	}
	p.project.setStatus(issue.Key, "todo")
	admitted := discoveryAdmission(t, d, issue.Key)
	later := source.waitFor(first.position, "the admission publication held on the daemon's bus", func(m discoveryMessage) bool {
		return m.StateID == first.StateID && m.Run == first.Run && m.moves(issue.Key, stateevent.FieldPhase, `"admitted"`)
	})
	requireDiscoveryAbsent(t, worker.base, discoveryProject, issue.Key)
	first = p.bus.forwardOnlyPublication(source, first)
	t.Logf("released %s's first publication at Dispatch stream sequence %d (state ID %s, run %s, daemon sequence %d); the later admission publication at daemon sequence %d remains on the daemon's bus",
		discoveryProject, first.position, first.StateID, first.Run, first.Seq, later.Seq)

	p.bus.waitAck(first.position)
	requireDiscoveryAbsent(t, worker.base, discoveryProject, issue.Key)
	var phases int
	if err := p.pool.QueryRow(t.Context(), `select count(*) from legion_observations
		where project = $1 and issue_key = $2 and field = 'phase'`, discoveryProject, issue.Key).Scan(&phases); err != nil || phases != 0 {
		t.Fatalf("Dispatch stored %d phase observations for %s while check-in was held (read error %v)", phases, issue.Key, err)
	}
	if !control {
		var registrations int
		if err := p.pool.QueryRow(t.Context(), `select count(*) from legion_daemon_check_ins
			where project in ($1, $2)`, discoveryProject, discoveryQuietProject).Scan(&registrations); err != nil || registrations != 0 {
			t.Fatalf("Dispatch registered %d projects while check-in was held (read error %v)", registrations, err)
		}
	}
	t.Logf("intake acknowledged stream sequence %d while the HTTPS check-in was held; Dispatch reported %s unconfigured with no read or state",
		first.position, issue.Key)
	checkIns.letThrough()
	if control {
		p.proxy.awaitExchange(t, discoveryCheckInPath, "old API", http.StatusNotFound)
		testwait.Eventually(t, "base Dispatch to log that it dropped "+discoveryProject+"'s state", func() bool {
			for _, entry := range dispatchlog.ServerLinesEitherForm(worker.output.String()) {
				project, _ := entry.Field("project")
				if project == discoveryProject && entry.Message == "legion intake: a state message for a project with no Legion setting is dropped" {
					return true
				}
			}
			return false
		})
		requireDiscoveryAbsent(t, worker.base, discoveryProject, issue.Key)
	} else {
		receipt := p.proxy.awaitRead(t, false)
		verifyDiscoveryReceipt(t, worker, p.pool, first, false, receipt, "start")
		if got := *receipt.snapshot.Daemon.StateSeq; got < later.Seq {
			t.Fatalf("snapshot %s covers daemon sequence %d, want at least the held admission at %d", receipt.id, got, later.Seq)
		}
		requireDiscoveryState(t, worker.base, issue.Key, admitted.Slot.Index)
		if history := discoveryHistory(t, p.pool, issue.Key, "phase", first.at); len(history) != 1 || string(history[0].Value) != `"admitted"` {
			t.Fatalf("phase history of %s from the authenticated snapshot = %v; want one admitted move", issue.Key, history)
		}
		var storedPhase, storedSlot string
		if err := p.pool.QueryRow(t.Context(), `select
			max(value #>> '{}') filter (where field = 'phase'),
			max(value #>> '{}') filter (where field = 'slot')
			from legion_current where project = $1 and issue_key = $2`, discoveryProject, issue.Key).Scan(&storedPhase, &storedSlot); err != nil ||
			storedPhase != "admitted" || storedSlot != fmt.Sprint(admitted.Slot.Index) {
			t.Fatalf("Dispatch stored phase %q and slot %q for %s, want admitted and %d (read error %v)",
				storedPhase, storedSlot, issue.Key, admitted.Slot.Index, err)
		}
		t.Logf("Dispatch recorded %s in phase %s with slot %s", issue.Key, storedPhase, storedSlot)
	}
	requireDiscoveryUnset(t, worker.base, p.pool)
	requireDiscoveryAbsent(t, worker.base, discoveryQuietProject, p.quietIssue)
	if !control {
		var quietRegistrations int
		if err := p.pool.QueryRow(t.Context(), `select count(*) from legion_daemon_check_ins
			where project = $1`, discoveryQuietProject).Scan(&quietRegistrations); err != nil || quietRegistrations != 0 {
			t.Fatalf("quiet project %s has %d check-ins (read error %v)", discoveryQuietProject, quietRegistrations, err)
		}
	}
	if got := p.bus.last(); got.position != first.position {
		t.Fatalf("Dispatch's stream received a later publication: first sequence %d, last sequence %d", first.position, got.position)
	}
}

func checkMixedDiscovery(t *testing.T, root, natsURL, baseBinary string, controlOnly bool) {
	admissionCap := 1
	if os.Getenv(discoveryBurstEnv) == "1" {
		admissionCap += discoveryBurstSize
	}
	candidateBinary := testbuild.EnvoyBinary(t, "./cmd/dispatch")
	proof, start := newDiscoveryLive(t, root, natsURL, baseBinary, candidateBinary, admissionCap)
	old, project, proxy, bus, pool := proof.candidate, proof.project, proof.proxy, proof.bus, proof.pool
	oldAPI, readAPI := proof.oldAPI, proof.readAPI
	proxy.route(oldAPI.base, oldAPI.base, "")

	first := project.create(asSession, "The first issue admitted without an address", map[string]any{
		"force": true, "labels": []string{"legion"},
	})
	_, daemonNATS := testnats.StartInProcess(t)
	publisher := startIdleRigListener(t, daemonNATS, "discovery-mixed-publications")
	source := discoveryBusFor(t, daemonNATS)
	workflowListener := project.cfg.EnvoyURL
	project.cfg.EnvoyURL = publisher.url
	d, stop := startDiscoveryDaemon(t, project.cfg, proxy.origin, proof.ca, proof.brokerURL, proof.identity())
	project.d = d
	proxy.awaitExchange(t, discoveryCheckInPath, "old API", http.StatusNotFound)
	project.setStatus(first.Key, "todo")
	admitted := discoveryAdmission(t, project.d, first.Key)
	published := source.waitFor(0, "the daemon's first admitted phase", func(m discoveryMessage) bool {
		return m.moves(first.Key, stateevent.FieldPhase, `"admitted"`)
	})
	firstMove := bus.forwardOnlyPublication(source, published)
	bus.waitAck(firstMove.position)
	t.Logf("forwarded only the admitted move at producer stream sequence %d to Dispatch stream sequence %d", published.position, firstMove.position)
	issueAPI := oldAPI.base
	if controlOnly {
		proxy.route(oldAPI.base, old.base, "")
		proxy.awaitExchange(t, discoveryCheckInPath, "old API", http.StatusNotFound)
		t.Logf("second check-in returned 404 through the previous intake replica at %s", old.base)
		issueAPI = readAPI.base
		var registered int
		if err := pool.QueryRow(t.Context(), `select count(*) from legion_daemon_check_ins where project = $1`, discoveryProject).Scan(&registered); err != nil || registered != 0 {
			t.Fatalf("candidate database has %d check-ins after both requests went to the previous API (read error %v)", registered, err)
		}
	}
	requireDiscoveryAbsent(t, issueAPI, discoveryProject, first.Key)
	requireDiscoveryUnset(t, old.base, pool)
	if got := discoveryHistory(t, pool, first.Key, "phase", firstMove.at); len(got) != 0 {
		t.Fatalf("old Dispatch recorded the admitted phase after acknowledging stream sequence %d: %v", firstMove.position, got)
	}
	t.Logf("old Dispatch acknowledged %s state ID %s run %s daemon sequence %d through stream sequence %d; the daemon served admitted with a slot and Dispatch reported the issue unconfigured",
		first.Key, firstMove.StateID, firstMove.Run, firstMove.Seq, firstMove.position)
	if controlOnly {
		t.Logf("candidate issue API returned %s unconfigured with null read and state after 404 check-ins on both previous replicas", first.Key)
		return
	}

	if !old.stop() {
		t.Fatal("old Dispatch did not release the intake")
	}
	candidate := start(candidateBinary, old.database, "all")
	proxy.route(readAPI.base, oldAPI.base, readAPI.base)

	receipt := proxy.awaitRead(t, true)
	requireDiscoveryState(t, readAPI.base, first.Key, admitted.Slot.Index)
	requireDiscoveryUnset(t, readAPI.base, pool)
	requireDiscoveryAbsent(t, readAPI.base, discoveryQuietProject, proof.quietIssue)
	if got := bus.last(); got.position != firstMove.position {
		t.Fatalf("Dispatch received another publication during takeover: first sequence %d, last sequence %d", firstMove.position, got.position)
	}
	requireRetainedDiscoveryPhase(t, pool, first.Key, firstMove)
	verifyDiscoveryReceipt(t, candidate, pool, firstMove, true, receipt, "start")
	snapshot := receipt.snapshot.Daemon
	confirmed := source.waitFor(published.position-1, "the uploaded daemon sequence on its publication stream", func(m discoveryMessage) bool {
		return m.StateID == snapshot.StateID && m.Run == snapshot.StateRun && m.Seq == *snapshot.StateSeq
	})
	t.Logf("snapshot %s covers daemon sequence %d, confirmed at producer stream sequence %d", receipt.id, confirmed.Seq, confirmed.position)

	project.cfg.EnvoyURL = workflowListener

	proof.candidate, proof.stopDaemon = candidate, stop
	proof.moveAcrossGap(first)
}

func discoveryAdmission(t *testing.T, d *daemon, key string) api.Issue {
	t.Helper()
	return testwait.Until(t, key+" to hold a slot in the daemon's authenticated state", func() (api.Issue, bool) {
		s, answered := d.readState()
		issue := s.Issues[key]
		return issue, answered && issue.Phase == phase.Admitted && issue.Slot != nil && slices.Contains(s.Admission.Active, key)
	})
}

func requireDiscoveryAbsent(t *testing.T, base, project, issue string) {
	t.Helper()
	got, evidence, err := readDiscoveryIssue(t, base, project, issue)
	if err != nil || got.Configured || got.State != nil || got.Read != nil {
		t.Fatalf("Legion detail for %s = %s (%v); want HTTP 200 with configured false and null read and state", issue, evidence, err)
	}
}

func requireDiscoveryUnset(t *testing.T, base string, pool *pgxpool.Pool) {
	t.Helper()
	status, body := dispatchAnswerAs(t, base, http.MethodGet, "/api/v2/projects/"+discoveryProject+"/legion/daemon", nil, asPerson)
	if status != http.StatusOK || string(bytes.TrimSpace(body)) != "null" {
		t.Fatalf("%s's daemon setting = %d %s, want 200 null", discoveryProject, status, body)
	}
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from legion_settings where project = $1`, discoveryProject).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("%s has %d saved settings rows, want zero (read error %v)", discoveryProject, rows, err)
	}
}

type discoveryIssue struct {
	Configured bool
	Read       *struct {
		At    time.Time `json:"at"`
		OK    bool      `json:"ok"`
		Error *string   `json:"error"`
	}
	State *struct {
		Phase string `json:"phase"`
		Slot  *int   `json:"slot"`
	}
}

func validateDiscoveryIssue(status int, body []byte, project, issue string) (discoveryIssue, error) {
	var got discoveryIssue
	var detail struct {
		Legion struct {
			Issue      string          `json:"issue"`
			Project    string          `json:"project"`
			Configured *bool           `json:"configured"`
			Read       json.RawMessage `json:"read"`
			State      json.RawMessage `json:"state"`
		} `json:"legion"`
	}
	if status != http.StatusOK {
		return got, fmt.Errorf("HTTP %d", status)
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		return got, err
	}
	data := detail.Legion
	if data.Issue != issue || data.Project != project || data.Configured == nil || data.Read == nil || data.State == nil {
		return got, errors.New("missing or mismatched Legion issue detail")
	}
	got.Configured = *data.Configured
	if err := json.Unmarshal(data.Read, &got.Read); err != nil {
		return got, err
	}
	if err := json.Unmarshal(data.State, &got.State); err != nil {
		return got, err
	}
	return got, nil
}

func readDiscoveryIssue(t *testing.T, base, project, issue string) (discoveryIssue, []byte, error) {
	t.Helper()
	status, body := dispatchAnswerAs(t, base, http.MethodGet, "/api/v2/issues/"+issue+"?include=legion&exclude=artifacts", nil, asPerson)
	got, err := validateDiscoveryIssue(status, body, project, issue)
	return got, body, err
}

func requireDiscoveryState(t *testing.T, base, issue string, slot int) {
	t.Helper()
	testwait.Until(t, "Dispatch's successful read and admitted phase for "+issue, func() (string, bool) {
		got, evidence, err := readDiscoveryIssue(t, base, discoveryProject, issue)
		ready := err == nil && got.Configured && got.Read != nil && got.Read.OK && got.Read.Error == nil && !got.Read.At.IsZero() &&
			got.State != nil && got.State.Phase == "admitted" && got.State.Slot != nil && *got.State.Slot == slot
		return fmt.Sprintf("%s (%v)", evidence, err), ready
	})
}

type discoveryObservation struct {
	Issue      string          `json:"issue"`
	Value      json.RawMessage `json:"value"`
	ObservedAt time.Time       `json:"observed_at"`
}

func requireRetainedDiscoveryPhase(t *testing.T, pool *pgxpool.Pool, issue string, move discoveryMessage) {
	t.Helper()
	want, err := time.Parse(time.RFC3339Nano, move.At)
	if err != nil {
		t.Fatalf("the retained publication for %s has invalid commit time %q: %v", issue, move.At, err)
	}
	got := discoveryHistory(t, pool, issue, "phase", move.at)
	if len(got) != 1 || string(got[0].Value) != `"admitted"` || !got[0].ObservedAt.Equal(want) {
		t.Fatalf("%s phase history = %v; want its one admitted move at the original publication time %s (stream sequence %d)", issue, got, want, move.position)
	}
}

func discoveryHistory(t *testing.T, pool *pgxpool.Pool, issue, field string, from time.Time) []discoveryObservation {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select issue_key, value, observed_at from legion_observations
		where project = $1 and ($2 = '' or issue_key = $2) and field = $3
			and observed_at >= $4 and observed_at < $5
		order by observed_at, id
	`, discoveryProject, issue, field, from.Add(-time.Minute), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("read history for %s %s: %v", issue, field, err)
	}
	defer rows.Close()
	var history []discoveryObservation
	for rows.Next() {
		var row discoveryObservation
		if err := rows.Scan(&row.Issue, &row.Value, &row.ObservedAt); err != nil {
			t.Fatalf("scan history for %s %s: %v", issue, field, err)
		}
		history = append(history, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("finish history for %s %s: %v", issue, field, err)
	}
	return history
}

type discoveryBus struct {
	t       *testing.T
	js      nats.JetStreamContext
	subject string
}

type discoveryMessage struct {
	stateevent.Message
	position uint64
	at       time.Time
}

func discoveryBusFor(t *testing.T, url string) discoveryBus {
	t.Helper()
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	token, err := listenerwire.LegionProjectToken(discoveryProject)
	if err != nil {
		t.Fatal(err)
	}
	return discoveryBus{t, js, "notifications.legion." + token + ".state"}
}

func (b discoveryBus) waitAck(position uint64) {
	b.t.Helper()
	testwait.Until(b.t, fmt.Sprintf("Dispatch state durable to acknowledge through stream sequence %d", position), func() (string, bool) {
		info, err := b.js.ConsumerInfo(testnatsstream.NotificationsStream, discoveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor %d; %d pending and %d awaiting ack", info.AckFloor.Stream, info.NumPending, info.NumAckPending),
			info.AckFloor.Stream >= position
	})
}

func (b discoveryBus) forwardOnlyPublication(source discoveryBus, message discoveryMessage) discoveryMessage {
	b.t.Helper()
	if _, err := b.js.GetLastMsg(testnatsstream.NotificationsStream, b.subject); !errors.Is(err, nats.ErrMsgNotFound) {
		b.t.Fatalf("Dispatch already has a project publication before forwarding stream sequence %d: %v", message.position, err)
	}
	raw, err := source.js.GetMsg(testnatsstream.NotificationsStream, message.position)
	if err != nil {
		b.t.Fatalf("read the publication at producer stream sequence %d: %v", message.position, err)
	}
	sent, err := b.js.PublishMsg(&nats.Msg{Subject: raw.Subject, Header: raw.Header, Data: raw.Data}, nats.ExpectStream(testnatsstream.NotificationsStream))
	if err != nil {
		b.t.Fatalf("forward the daemon publication to Dispatch: %v", err)
	}
	message.position = sent.Sequence
	return message
}

func (b discoveryBus) decode(raw *nats.RawStreamMsg) discoveryMessage {
	b.t.Helper()
	envelope, err := listenerwire.DecodeEnvelope(raw.Data)
	if err != nil {
		b.t.Fatal(err)
	}
	m := discoveryMessage{position: raw.Sequence, at: raw.Time}
	if err := json.Unmarshal([]byte(envelope.Payload), &m.Message); err != nil || m.Project != discoveryProject || m.Seq <= 0 || m.Run == "" || m.StateID == "" {
		b.t.Fatalf("stream sequence %d has no usable %s daemon publication: %+v (%v)", raw.Sequence, discoveryProject, m.Message, err)
	}
	return m
}

func (b discoveryBus) last() discoveryMessage {
	b.t.Helper()
	raw, err := b.js.GetLastMsg(testnatsstream.NotificationsStream, b.subject)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.decode(raw)
}

func (b discoveryBus) waitFor(after uint64, label string, match func(discoveryMessage) bool, within ...time.Duration) discoveryMessage {
	b.t.Helper()
	read := func() (discoveryMessage, bool) {
		last, err := b.js.GetLastMsg(testnatsstream.NotificationsStream, b.subject)
		if err != nil || last.Sequence <= after {
			return discoveryMessage{}, false
		}
		for seq := after + 1; seq <= last.Sequence; seq++ {
			raw, err := b.js.GetMsg(testnatsstream.NotificationsStream, seq)
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				b.t.Fatalf("read retained stream sequence %d: %v", seq, err)
			}
			after = seq
			if raw.Subject != b.subject {
				continue
			}
			got := b.decode(raw)
			if match(got) {
				return got, true
			}
		}
		return b.decode(last), false
	}
	if len(within) == 0 {
		return testwait.Until(b.t, label, read)
	}
	var matchResult discoveryMessage
	testwait.WithinPolling(b.t, within[0], 25*time.Millisecond, label, func() bool {
		var ok bool
		matchResult, ok = read()
		return ok
	})
	return matchResult
}

func (m discoveryMessage) moves(issue string, field stateevent.Field, value string) bool {
	for _, payload := range m.Events {
		var event stateevent.Event
		if json.Unmarshal(payload, &event) == nil && event.Issue == issue {
			for _, change := range event.Changes {
				if change.Field == field && string(change.New) == value {
					return true
				}
			}
		}
	}
	return false
}
