//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const rollbackDispatchRevision = "328134a6d8647e883f0ed6560cbe0c73fed35528"
const rollbackDaemonRevision = "77cf3658d222a6a944a965239ebac14d02eff711"
const rollbackSettingPath = "/api/v2/projects/" + discoveryProject + "/legion/daemon"
const rollbackStatePath = "/legion/v1/state?view=observed"

func TestDispatchDiscoveryRollbackLive(t *testing.T) {
	oldDispatch := os.Getenv("LEGION_E2E_ROLLBACK_DISPATCH")
	if oldDispatch == "" {
		t.Skip("scripts/e2e/dispatch-discovery-rollback.sh supplies the release binaries and the private bus")
	}
	oldDaemon := os.Getenv("LEGION_E2E_ROLLBACK_LEGIOND")
	candidate := os.Getenv("LEGION_E2E_ROLLBACK_CANDIDATE_DISPATCH")
	candidateRevision := os.Getenv("LEGION_E2E_ROLLBACK_CANDIDATE_REVISION")
	root, natsURL := os.Getenv("LEGION_E2E_REPO_ROOT"), os.Getenv(liveNATSURLEnv)
	if oldDaemon == "" || candidate == "" || candidateRevision == "" || root == "" || natsURL == "" {
		t.Fatal("the private rollback runner must supply both releases, the candidate, the checkout and JetStream")
	}

	ca, dispatchProxy := newDiscoveryProxy(t)
	broker := ciphertest.NewRig(t)
	brokerAccount := writeSecret(t, "dispatch-broker-account", broker.UIToken)
	mintSubject := func() string {
		return writeSecret(t, "daemon-broker-subject", broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "rollback-"+strings.ToLower(randomSuffix(t))))
	}
	listener := startIdleRigListener(t, natsURL, "dispatch-discovery-rollback")
	reader := "state-reader-" + randomSuffix(t) + randomSuffix(t) + randomSuffix(t)
	stateToken := writeSecret(t, discoveryProject, reader)
	bound := newRollbackStateProxy(t, reader)

	startDispatch := func(binary, database, roles, revision string) *scratchDispatch {
		d := startScratchDispatchOn(t, scratchDispatchOptions{
			root: root, binary: binary, database: database, natsURL: natsURL, log: os.Stderr,
			env: []string{
				"DISPATCH_ROLES=" + roles,
				"DISPATCH_SERVER_URL=" + dispatchProxy.origin,
				"DISPATCH_PROOF_ORIGINS=" + dispatchProxy.origin,
				"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + brokerAccount,
				"DISPATCH_LEGION_STATE_TOKEN_DIR=" + filepath.Dir(stateToken),
				"DISPATCH_LEGION_STATE_TOKEN_URLS=" + discoveryProject + "=" + bound.server.URL,
				"ENVOY_URL=" + listener.url,
				"DISPATCH_SIGNING_KEY=discovery-rollback-fixture-key",
			},
		})
		verifyRollbackDispatch(t, d, revision)
		return d
	}
	oldAPI := startDispatch(oldDispatch, "", "api", rollbackDispatchRevision)
	readAPI := startDispatch(candidate, oldAPI.database, "api", candidateRevision)
	old := startDispatch(oldDispatch, oldAPI.database, "all", rollbackDispatchRevision)
	dispatchProxy.route(oldAPI.base, "", "")
	scratchProject(t, oldAPI.base, discoveryProject, "acme/widgets")
	pool, err := pgxpool.New(t.Context(), old.database)
	if err != nil {
		t.Fatal("open the scratch Dispatch store")
	}
	t.Cleanup(pool.Close)
	bus := discoveryBusFor(t, natsURL)
	bus.waitAck(0)

	cfg := testConfigOn(t, testdb.PlainDatabase(t, "discovery_rollback_daemon"))
	cfg.Project, cfg.Projects = discoveryProject, map[string]config.Project{discoveryProject: {}}
	cfg.DispatchURL, cfg.EnvoyURL = dispatchProxy.origin, listener.url
	cfg.NatsURLs, cfg.DispatchTokenBroker = []string{natsURL}, true
	cfg.DispatchTokenFile = writeSecret(t, "dispatch-pane-token", "rollback-pane-test-bearer")
	cfg.StateTokenFile, cfg.AdmissionCap, cfg.Revision = stateToken, 10, candidateRevision
	legacy := newRollbackDaemonLauncher(t, root, oldDaemon, ca, broker.URL, mintSubject)
	project := &personHandoverRig{t: t, baseURL: oldAPI.base, cfg: cfg}
	proof := discoveryRollbackProof{t: t, pool: pool, bus: bus, project: project, bound: bound}

	first := proof.file("First admission on the released daemon")
	backend, stop := legacy.start(t, cfg)
	bound.route(backend.base)
	proof.requireRefusedWithoutBoundBearer(backend.base)
	firstMove := proof.admit(backend, first, 0)
	bus.waitAck(firstMove.position)
	requireDiscoveryAbsent(t, oldAPI.base, discoveryProject, first.Key)
	if prior := proof.latestRead(); prior != 0 {
		t.Fatalf("the addressless release recorded whole read %d before the setting was written", prior)
	}
	proof.putSetting(oldAPI.base)
	proof.requireLegacyRead("previous Dispatch and daemon", firstMove, first.Key, 0, 0, true, "start")
	proof.requireIssueState(oldAPI.base, backend, first.Key)
	proof.requireSetting(oldAPI.base, false)

	dispatchProxy.route(readAPI.base, "", readAPI.base)
	if !old.stop() {
		t.Fatal("previous Dispatch did not release the intake")
	}
	before, calls := proof.latestRead(), bound.count.Load()
	proof.ageReadThrottle()
	head := startDispatch(candidate, old.database, "all", candidateRevision)
	proof.requireIssueState(readAPI.base, backend, first.Key)
	proof.requireSetting(readAPI.base, false)

	proof.requireIdleCursor()
	proof.putSetting(readAPI.base)
	proof.requireLegacyRead("same-address PUT on candidate Dispatch with the released daemon", firstMove, first.Key, before, calls, true, "start")
	retained := proof.savedRow()

	stop()
	baseline := bus.last()
	bus.waitAck(baseline.position)
	if !head.stop() {
		t.Fatal("candidate Dispatch did not release the intake before the upgrade")
	}
	resumeIntake := proof.holdIntake()
	head.start()
	project.baseURL = readAPI.base
	upgrade := proof.file("Admission on the discovery-capable daemon")
	checkIns := holdDiscoveryRequest(t, &dispatchProxy.checkInGate)
	newDaemon, stopNew := startDiscoveryDaemon(t, cfg, dispatchProxy.origin, ca, broker.URL, mintSubject())
	project.setStatus(first.Key, "backlog")
	released := bus.waitFor(baseline.position, "the upgraded daemon to release the first issue's slot", func(m discoveryMessage) bool {
		return m.Run != baseline.Run && m.moves(first.Key, stateevent.FieldSlot, "null")
	})
	upgradeMove := proof.admit(newDaemon, upgrade, released.position)
	verifyRollbackDirectReads(t, newDaemon, upgrade.Key, reader)
	proof.cutPending(baseline, upgradeMove)
	before, calls = proof.latestRead(), bound.count.Load()
	proof.ageReadThrottle()
	checkIns.letThrough()
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "the upgraded daemon's accepted check-in while intake is held", func() bool {
		var run string
		err := pool.QueryRow(t.Context(), `select state_run from legion_daemon_check_ins
			where project = $1 and lease_until > now()`, discoveryProject).Scan(&run)
		return err == nil && run == upgradeMove.Run
	})
	resumeIntake()
	receipt := dispatchProxy.awaitRead(t, false)
	if receipt.snapshot == nil || receipt.snapshot.Issues[upgrade.Key].Phase != phase.Admitted || receipt.snapshot.Issues[first.Key].Slot != nil {
		t.Fatalf("authenticated snapshot %s does not contain the upgrade admission and the first issue's slot release", receipt.id)
	}
	reason := proof.awaitRead(before, true, "start", "gap")
	verifyDiscoveryReceipt(t, head, pool, upgradeMove, false, receipt, reason)
	proof.requireIssueState(readAPI.base, newDaemon, upgrade.Key)
	proof.requireSetting(readAPI.base, true)
	proof.requireSavedRow(retained)
	if bound.count.Load() != calls {
		t.Fatal("the authenticated snapshot also issued a legacy state request")
	}
	t.Logf("k5 upgrade: %s lost its slot at state sequence %d and %s reached admitted at %d; GET %s returned HTTP 200 null with the saved row retained",
		first.Key, released.Seq, upgrade.Key, upgradeMove.Seq, rollbackSettingPath)

	stopNew()
	baseline = bus.last()
	bus.waitAck(baseline.position)
	if !head.stop() {
		t.Fatal("candidate Dispatch did not release the intake before rollback")
	}
	proof.expireCheckIn(upgradeMove.Run)
	resumeIntake = proof.holdIntake()
	head.start()
	backend, stop = legacy.start(t, cfg)
	bound.route(backend.base)
	fallback, candidateTrigger := proof.freshGap(backend, baseline, "on candidate Dispatch after daemon rollback")
	before, calls = proof.latestRead(), bound.count.Load()
	proof.ageReadThrottle()
	resumeIntake()
	proof.requireLegacyRead("candidate Dispatch after daemon rollback and check-in expiry", fallback.discoveryMessage, fallback.Issue, before, calls, true, "gap")
	bus.waitAck(candidateTrigger.position)
	proof.requireIssueState(readAPI.base, backend, fallback.Issue)
	proof.requireFreshPhase(fallback)
	proof.requireSetting(readAPI.base, true)
	proof.requireSavedRow(retained)

	stop()
	baseline = bus.last()
	bus.waitAck(baseline.position)
	if !head.stop() {
		t.Fatal("candidate Dispatch did not release the intake before switching to the previous release")
	}
	resumeIntake = proof.holdIntake()
	old.start()
	dispatchProxy.route(oldAPI.base, "", "")
	project.baseURL = oldAPI.base
	backend, stop = legacy.start(t, cfg)
	bound.route(backend.base)
	rollback, trigger := proof.freshGap(backend, baseline, "after rollback")
	proof.requireSetting(oldAPI.base, false)
	proof.requireSavedRow(retained)
	before, calls = proof.latestRead(), bound.count.Load()
	proof.ageReadThrottle()
	resumeIntake()
	proof.requireLegacyRead("previous Dispatch after daemon rollback", rollback.discoveryMessage, rollback.Issue, before, calls, true, "gap")
	bus.waitAck(trigger.position)
	proof.requireIssueState(oldAPI.base, backend, rollback.Issue)
	proof.requireFreshPhase(rollback)
	proof.requireSavedRow(retained)

	t.Run("OldAddressMovementControl", func(t *testing.T) {
		control := proof
		control.t, control.bus.t = t, t
		controlProject := *project
		controlProject.t = t
		control.project = &controlProject
		stop()
		baseline = control.bus.last()
		control.bus.waitAck(baseline.position)
		if !old.stop() {
			t.Fatal("previous Dispatch did not release the intake before the movement control")
		}
		resumeIntake := control.holdIntake()
		old.start()
		moved, stopMoved := legacy.start(t, cfg)
		defer stopMoved()
		if moved.base == backend.base {
			t.Fatalf("movement control reused the previous daemon port %s", moved.base)
		}
		move, trigger := control.freshGap(moved, baseline, "after moving the old daemon")
		control.requireDirectRead(moved.base, reader, move)
		before, calls := control.latestRead(), bound.count.Load()
		control.ageReadThrottle()
		resumeIntake()
		control.requireLegacyRead("k2 old-address movement control", move.discoveryMessage, move.Issue, before, calls, false, "gap")
		control.requireNoAdmittedPhase(oldAPI.base, move.Issue)
		control.requireNoMove(move)
		control.requireSavedRow(retained)
		t.Logf("k2 movement control: %s served the missing move at %s; saved address %s could not reach the stopped upstream %s (gap trigger stream sequence %d)", move.Issue, moved.base, bound.server.URL, backend.base, trigger.position)
	})
	if t.Failed() {
		return
	}

	if !old.stop() {
		t.Fatal("previous Dispatch did not release the intake before the missing-row control")
	}
	resumeIntake = proof.holdIntake()
	old.start()
	baseline = bus.last()
	backend, _ = legacy.start(t, cfg)
	bound.route(backend.base)
	removed, trigger := proof.freshGap(backend, baseline, "after removing the saved row")
	before, calls = proof.latestRead(), bound.count.Load()
	var deleted string
	if err := pool.QueryRow(t.Context(), `delete from legion_settings where project = $1 returning state_url`, discoveryProject).Scan(&deleted); err != nil || deleted != bound.server.URL {
		t.Fatalf("delete the scratch setting for %s: removed the bound URL = %t, error = %v", discoveryProject, deleted == bound.server.URL, err)
	}
	proof.requireSetting(oldAPI.base, true)
	proof.requireDirectRead(backend.base, reader, removed)
	resumeIntake()
	bus.waitAck(trigger.position)
	if proof.latestRead() != before || bound.count.Load() != calls {
		t.Fatal("previous Dispatch made a whole read without the saved row")
	}
	requireDiscoveryAbsent(t, oldAPI.base, discoveryProject, removed.Issue)
	proof.requireNoMove(removed)
	t.Logf("k5 missing-row control: previous Dispatch acknowledged gap trigger stream sequence %d; the old daemon directly served %s admitted at state sequence %d; no whole read or phase observation was stored and Dispatch reported the issue unconfigured",
		trigger.position, removed.Issue, removed.Seq)

	if !old.stop() {
		t.Fatal("previous Dispatch did not release intake before checking the held read")
	}
	t.Run("SameAddressWithHeldRead", func(t *testing.T) {
		verifyRollbackHeldSetting(t, pool, oldAPI.base, readAPI.base, bound.server.URL)
	})
}

func verifyRollbackHeldSetting(t *testing.T, pool *pgxpool.Pool, previous, candidate, address string) {
	const project = "HELD"
	const path = "/api/v2/projects/" + project + "/legion/daemon"
	scratchProject(t, previous, project, "acme/held-history")
	put := func(base, url string) {
		t.Helper()
		status, body := dispatchAnswerAs(t, base, http.MethodPut, path, map[string]string{"state_url": url}, asPerson)
		var setting struct {
			StateURL string `json:"state_url"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &setting) != nil || setting.StateURL != url {
			t.Fatalf("PUT %s on %s returned HTTP %d %s, want the exact address %s", path, base, status, body, url)
		}
	}
	put(previous, address)
	if _, err := pool.Exec(t.Context(), `insert into legion_event_cursors
		(project, state_url, state_id, run, last_seq, read_reasons, last_read_started_at, read_holder, read_holds)
		values ($1, $2, 'held-store', 'held-run', 10, '{gap}', now(), 42, 3)`, project, address); err != nil {
		t.Fatalf("seed a pending gap read and its held stream position: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `insert into legion_event_parts
		(project, first_seq, last_seq, run, state_id, at, bytes, events)
		values ($1, 11, 11, 'held-run', 'held-store', now(), 2, '[]')`, project); err != nil {
		t.Fatalf("seed the held multipart transaction: %v", err)
	}
	type heldRead struct{ cursor, parts string }
	read := func() heldRead {
		t.Helper()
		var held heldRead
		if err := pool.QueryRow(t.Context(), `select to_jsonb(c)::text,
			coalesce((select jsonb_agg(to_jsonb(p) order by p.first_seq) from legion_event_parts p
				where p.project = c.project), '[]')::text
			from legion_event_cursors c where c.project = $1`, project).Scan(&held.cursor, &held.parts); err != nil {
			t.Fatalf("read the held cursor and multipart transaction: %v", err)
		}
		return held
	}
	before := read()
	if before.parts == "[]" {
		t.Fatal("the held multipart control has no input row")
	}
	for _, replica := range []struct{ name, base string }{{"released Dispatch", previous}, {"candidate Dispatch", candidate}} {
		put(replica.base, address)
		if after := read(); after != before {
			t.Fatalf("%s changed the held cursor or parts after the same-address PUT:\nbefore: %+v\nafter: %+v", replica.name, before, after)
		}
		t.Logf("%s preserved the cursor, pending gap read and held multipart transaction after PUT of the same address", replica.name)
	}
	secondary := httptest.NewServer(http.NotFoundHandler())
	defer secondary.Close()
	put(candidate, secondary.URL)
	if after := read(); after.cursor == before.cursor || after.parts != "[]" {
		t.Fatalf("the changed-address control did not reset the cursor and clear held parts: %+v", after)
	}
	t.Log("the changed-address control reset the cursor and cleared the held part")
}

func verifyRollbackDispatch(t *testing.T, d *scratchDispatch, revision string) {
	t.Helper()
	status, body := dispatchAnswerAs(t, d.base, http.MethodGet, "/healthz", nil, asPerson)
	var health struct {
		Commit string `json:"commit"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &health) != nil || health.Commit != revision {
		t.Fatalf("Dispatch GET /healthz = HTTP %d, revision %q; want HTTP 200 and %s", status, health.Commit, revision)
	}
	t.Logf("Dispatch GET /healthz HTTP 200 revision %s at %s", health.Commit, d.base)
}

type rollbackExchange struct {
	status int
	exact  bool
	state  api.ObservedState
}

type rollbackStateProxy struct {
	server    *httptest.Server
	upstream  atomic.Pointer[httputil.ReverseProxy]
	exchanges chan rollbackExchange
	count     atomic.Int64
}

func newRollbackStateProxy(t *testing.T, token string) *rollbackStateProxy {
	t.Helper()
	p := &rollbackStateProxy{exchanges: make(chan rollbackExchange, 64)}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != rollbackStatePath {
			t.Errorf("legacy read used %s %s; want GET %s", r.Method, r.URL.Path, rollbackStatePath)
			http.NotFound(w, r)
			return
		}
		x := rollbackExchange{exact: len(r.Header.Values("Authorization")) == 1 && r.Header.Get("Authorization") == "Bearer "+token}
		upstream := p.upstream.Load()
		if upstream == nil {
			http.Error(w, "the bound daemon has not started", http.StatusServiceUnavailable)
			return
		}
		forward := *upstream
		forward.ModifyResponse = func(res *http.Response) error {
			x.status = res.StatusCode
			if res.StatusCode == http.StatusOK {
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || json.Unmarshal(body, &x.state) != nil {
					return errors.New("could not decode whole state from the real daemon")
				}
				res.Body = io.NopCloser(bytes.NewReader(body))
			}
			return nil
		}
		forward.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
			x.status = http.StatusBadGateway
			http.Error(w, "the bound daemon did not answer", x.status)
		}
		forward.ServeHTTP(w, r)
		p.count.Add(1)
		select {
		case p.exchanges <- x:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *rollbackStateProxy) route(base string) {
	p.upstream.Store(&httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
		req.SetURL(&url.URL{Scheme: "http", Host: strings.TrimPrefix(base, "http://")})
	}})
}

type discoveryRollbackProof struct {
	t       *testing.T
	pool    *pgxpool.Pool
	bus     discoveryBus
	project *personHandoverRig
	bound   *rollbackStateProxy
}

func (p discoveryRollbackProof) file(title string) scratchIssue {
	return p.project.create(asSession, title, map[string]any{"force": true, "labels": []string{"legion"}})
}

func (p discoveryRollbackProof) admit(d *daemon, issue scratchIssue, after uint64) discoveryMessage {
	p.t.Helper()
	p.project.setStatus(issue.Key, "todo")
	discoveryAdmission(p.t, d, issue.Key)
	return p.bus.waitFor(after, issue.Key+" to publish an admitted phase", func(m discoveryMessage) bool {
		return m.moves(issue.Key, stateevent.FieldPhase, `"admitted"`)
	})
}

type rollbackMove struct {
	discoveryMessage
	Issue string
}

func (p discoveryRollbackProof) freshGap(d *daemon, baseline discoveryMessage, description string) (rollbackMove, discoveryMessage) {
	p.t.Helper()
	fresh := p.file("The missing admission " + description)
	trigger := p.file("The retained trigger " + description)
	move := p.admit(d, fresh, baseline.position)
	wake := p.admit(d, trigger, move.position)
	if move.StateID != baseline.StateID || wake.StateID != move.StateID || move.Run == baseline.Run || wake.Run != move.Run {
		p.t.Fatalf("%s and %s did not publish in a new daemon run on the original store %s", fresh.Key, trigger.Key, baseline.StateID)
	}
	p.cutPending(baseline, wake)
	return rollbackMove{move, fresh.Key}, wake
}

func (p discoveryRollbackProof) cutPending(baseline, trigger discoveryMessage) {
	p.t.Helper()
	stream := testnatsstream.NotificationsStream
	info, err := p.bus.js.ConsumerInfo(stream, discoveryDurable)
	if err != nil || info.Delivered.Stream >= trigger.position {
		p.t.Fatalf("the old intake already delivered trigger stream sequence %d or its durable is unreadable: %v", trigger.position, err)
	}
	var removed int
	for position := baseline.position + 1; position < trigger.position; position++ {
		raw, err := p.bus.js.GetMsg(stream, position)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			p.t.Fatalf("read stream sequence %d: %v", position, err)
		}
		if raw.Subject != p.bus.subject {
			continue
		}
		if raw.Sequence <= info.Delivered.Stream {
			p.t.Fatalf("the intake already received stream sequence %d; cannot use it to force a fresh read", raw.Sequence)
		}
		if err := p.bus.js.DeleteMsg(stream, raw.Sequence); err != nil {
			p.t.Fatalf("remove pending stream sequence %d: %v", raw.Sequence, err)
		}
		if _, err := p.bus.js.GetMsg(stream, raw.Sequence); !errors.Is(err, nats.ErrMsgNotFound) {
			p.t.Fatalf("reopen deleted stream sequence %d: %v; want message not found", raw.Sequence, err)
		}
		removed++
	}
	if removed == 0 || trigger.FirstSeq <= baseline.Seq+1 {
		p.t.Fatalf("removed %d state messages; sequence %d follows %d without a proved gap", removed, trigger.FirstSeq, baseline.Seq)
	}
	p.t.Logf("removed %d pending %s publications between stream sequences %d and %d; daemon sequences %d then %d (state ID %s, run %s)",
		removed, discoveryProject, baseline.position, trigger.position, baseline.Seq, trigger.FirstSeq, trigger.StateID, trigger.Run)
}

func (p discoveryRollbackProof) requireRefusedWithoutBoundBearer(base string) {
	p.t.Helper()
	for _, token := range []string{"", "incorrect-" + randomSuffix(p.t)} {
		status, _ := dispatchAnswerWith(p.t, base, http.MethodGet, rollbackStatePath, nil, func(r *http.Request) {
			if token != "" {
				bearing(token)(r)
			}
		})
		if status != http.StatusForbidden {
			p.t.Fatalf("GET %s without the bound bearer returned HTTP %d, want 403", rollbackStatePath, status)
		}
	}
	p.t.Logf("released daemon GET %s returned HTTP 403 with absent and wrong bearer", rollbackStatePath)
}

func verifyRollbackDirectReads(t *testing.T, daemon *daemon, issue, reader string) {
	t.Helper()
	recordPath := "/legion/v1/issues/" + issue + "/record"
	for _, path := range []string{rollbackStatePath, recordPath} {
		for _, bearer := range []string{"", "incorrect-" + randomSuffix(t)} {
			status, _ := daemon.requestAs(http.MethodGet, path, nil, bearer)
			if status != http.StatusForbidden {
				t.Fatalf("candidate daemon GET %s with absent or wrong bearer returned HTTP %d, want 403", path, status)
			}
		}
		status, body := daemon.requestAs(http.MethodGet, path, nil, reader)
		if status != http.StatusOK {
			t.Fatalf("candidate daemon GET %s with its read-only bearer returned HTTP %d, want 200", path, status)
		}
		if path == rollbackStatePath {
			var state api.ObservedState
			if err := json.Unmarshal(body, &state); err != nil || state.Daemon.Project != discoveryProject || state.Issues[issue].Phase != phase.Admitted {
				t.Fatalf("candidate daemon state did not contain the admitted issue %s in %s", issue, discoveryProject)
			}
		} else {
			var record api.Issue
			if err := json.Unmarshal(body, &record); err != nil || record.Key != issue || record.Phase != phase.Admitted {
				t.Fatalf("candidate daemon record did not contain the admitted issue %s", issue)
			}
		}
	}
	t.Logf("candidate daemon state and issue record returned HTTP 403 for absent and wrong bearers and HTTP 200 for the project reader")
}

func (p discoveryRollbackProof) putSetting(base string) {
	p.t.Helper()
	status, body := dispatchAnswerAs(p.t, base, http.MethodPut, rollbackSettingPath, map[string]string{"state_url": p.bound.server.URL}, asPerson)
	var setting struct {
		StateURL string `json:"state_url"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &setting) != nil || setting.StateURL != p.bound.server.URL {
		p.t.Fatalf("PUT %s = HTTP %d, returned the exact address = %t; want HTTP 200 and %s", rollbackSettingPath, status, setting.StateURL == p.bound.server.URL, p.bound.server.URL)
	}
	p.t.Logf("PUT %s returned HTTP 200 with state_url=%s", rollbackSettingPath, setting.StateURL)
}

func (p discoveryRollbackProof) requireSetting(base string, unset bool) {
	p.t.Helper()
	status, body := dispatchAnswerAs(p.t, base, http.MethodGet, rollbackSettingPath, nil, asPerson)
	var setting *struct {
		StateURL string `json:"state_url"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &setting) != nil ||
		(unset && setting != nil) || (!unset && (setting == nil || setting.StateURL != p.bound.server.URL)) {
		p.t.Fatalf("GET %s = HTTP %d, null = %t; want HTTP 200 with null = %t and exact address when set", rollbackSettingPath, status, bytes.Equal(bytes.TrimSpace(body), []byte("null")), unset)
	}
}

func (p discoveryRollbackProof) savedRow() string {
	p.t.Helper()
	var address, row string
	if err := p.pool.QueryRow(p.t.Context(), `select state_url, to_jsonb(s)::text from legion_settings s where project = $1`, discoveryProject).Scan(&address, &row); err != nil || address != p.bound.server.URL {
		p.t.Fatalf("the scratch database does not retain the exact saved address: %v", err)
	}
	return row
}

func (p discoveryRollbackProof) requireSavedRow(want string) {
	p.t.Helper()
	if got := p.savedRow(); got != want {
		p.t.Fatalf("the saved Legion setting changed: got %s, want %s", got, want)
	}
	p.t.Logf("unchanged persisted legion_settings row %s", want)
}

func (p discoveryRollbackProof) requireIdleCursor() {
	p.t.Helper()
	var idle bool
	if err := p.pool.QueryRow(p.t.Context(), `select cardinality(read_reasons) = 0 and read_holder is null from legion_event_cursors where project = $1`, discoveryProject).Scan(&idle); err != nil || !idle {
		p.t.Fatalf("same-address PUT needs a cursor with no owed or held read: idle %t, error %v", idle, err)
	}
}

func (p discoveryRollbackProof) holdIntake() func() {
	p.t.Helper()
	const lease = "delivery-consumer-" + discoveryDurable
	conn, err := p.pool.Acquire(p.t.Context())
	if err != nil {
		p.t.Fatalf("open the scratch session for the %s lease: %v", lease, err)
	}
	var held bool
	if err := conn.QueryRow(p.t.Context(), `select pg_try_advisory_lock(0x4C4F4F50, hashtext($1))`, lease).Scan(&held); err != nil || !held {
		conn.Release()
		p.t.Fatalf("take the %s lease before starting Dispatch: held %t, error %v", lease, held, err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := conn.Hijack().Close(ctx); err != nil {
				p.t.Errorf("close the scratch session holding the %s lease: %v", lease, err)
			}
		})
	}
	p.t.Cleanup(release)
	p.t.Logf("held %s while Dispatch publishes issue changes and the daemon publishes state", lease)
	return release
}

func (p discoveryRollbackProof) expireCheckIn(run string) {
	p.t.Helper()
	var accepted, expired time.Time
	err := p.pool.QueryRow(p.t.Context(), `update legion_daemon_check_ins
		set last_check_in_at = last_check_in_at - interval '2 minutes',
			lease_until = lease_until - interval '2 minutes'
		where project = $1 and state_run = $2 and lease_until > now()
		returning last_check_in_at, lease_until`, discoveryProject, run).Scan(&accepted, &expired)
	if err != nil || expired.Sub(accepted) != 90*time.Second || !expired.Before(time.Now()) {
		p.t.Fatalf("expire the candidate daemon's live check-in for run %s: accepted %s, lease until %s, error %v", run, accepted, expired, err)
	}
	p.t.Logf("expired the scratch check-in for %s run %s by moving its timestamps to %s through %s",
		discoveryProject, run, accepted.UTC().Format(time.RFC3339Nano), expired.UTC().Format(time.RFC3339Nano))
}

func (p discoveryRollbackProof) ageReadThrottle() {
	p.t.Helper()
	tag, err := p.pool.Exec(p.t.Context(), `update legion_event_cursors set last_read_started_at = now() - interval '2 minutes' where project = $1`, discoveryProject)
	if err != nil || tag.RowsAffected() != 1 {
		p.t.Fatalf("move the scratch cursor past its one-minute read cooldown: %v (%d rows)", err, tag.RowsAffected())
	}
}

func (p discoveryRollbackProof) latestRead() int64 {
	p.t.Helper()
	var id int64
	if err := p.pool.QueryRow(p.t.Context(), `select coalesce(max(id), 0) from legion_reads where project = $1 and kind = 'read'`, discoveryProject).Scan(&id); err != nil {
		p.t.Fatalf("read the scratch database's whole-read position: %v", err)
	}
	return id
}

func (p discoveryRollbackProof) awaitRead(after int64, wantOK bool, reasons ...string) string {
	p.t.Helper()
	type record struct {
		ID     int64
		Reason string
		OK     bool
		Bytes  int64
	}
	var read record
	testwait.WithinPolling(p.t, 2*time.Minute, 100*time.Millisecond, "fresh persisted whole-read result", func() bool {
		err := p.pool.QueryRow(p.t.Context(), `select id, reason, ok, bytes from legion_reads where project = $1 and kind = 'read' and id > $2 order by id limit 1`, discoveryProject, after).Scan(&read.ID, &read.Reason, &read.OK, &read.Bytes)
		return err == nil
	})
	if read.OK != wantOK || !slices.Contains(reasons, read.Reason) || read.Bytes == 0 {
		p.t.Fatalf("persisted whole read %+v; want reason in %v, ok %t and a response body", read, reasons, wantOK)
	}
	p.t.Logf("legion_reads id=%d kind=read reason=%s ok=%t bytes=%d", read.ID, read.Reason, read.OK, read.Bytes)
	return read.Reason
}

func (p discoveryRollbackProof) requireLegacyRead(label string, move discoveryMessage, issue string, after, calls int64, wantOK bool, reason string) {
	p.t.Helper()
	p.awaitRead(after, wantOK, reason)
	x := testwait.Receive(p.t, label+" to request the observed state at the bound address", p.bound.exchanges)
	status := http.StatusBadGateway
	if wantOK {
		status = http.StatusOK
	}
	if p.bound.count.Load() != calls+1 || !x.exact || x.status != status {
		p.t.Fatalf("%s: GET %s at %s returned HTTP %d, bearer byte-equal %t, calls %d; want HTTP %d and one new request with the exact bearer",
			label, rollbackStatePath, p.bound.server.URL, x.status, x.exact, p.bound.count.Load()-calls, status)
	}
	info := x.state.Daemon
	if wantOK && (info.Project != discoveryProject || info.StateID != move.StateID || info.StateRun != move.Run || info.StateSeq == nil || *info.StateSeq < move.Seq || x.state.Issues[issue].Phase != phase.Admitted) {
		p.t.Fatalf("%s: the HTTP snapshot does not cover %s admitted at %s/%s/%d", label, issue, move.StateID, move.Run, move.Seq)
	}
	p.t.Logf("%s: GET %s at %s returned HTTP %d with the exact bound bearer; expected move %s, state ID %s, run %s, sequence %d",
		label, rollbackStatePath, p.bound.server.URL, x.status, issue, move.StateID, move.Run, move.Seq)
}

func (p discoveryRollbackProof) requireIssueState(base string, d *daemon, issue string) {
	p.t.Helper()
	state := discoveryAdmission(p.t, d, issue)
	requireDiscoveryState(p.t, base, issue, state.Slot.Index)
	p.t.Logf("Dispatch recorded %s with phase admitted, slot %d and a successful read", issue, state.Slot.Index)
}

func (p discoveryRollbackProof) requireDirectRead(base, reader string, move rollbackMove) {
	p.t.Helper()
	status, body := dispatchAnswerWith(p.t, base, http.MethodGet, rollbackStatePath, nil, bearing(reader))
	var state api.ObservedState
	if status != http.StatusOK || json.Unmarshal(body, &state) != nil || state.Daemon.StateRun != move.Run ||
		state.Issues[move.Issue].Phase != phase.Admitted {
		p.t.Fatalf("direct GET %s at %s = HTTP %d; want HTTP 200 with the fresh admission from run %s", rollbackStatePath, base, status, move.Run)
	}
	p.t.Logf("direct GET %s at %s returned HTTP 200 with %s admitted and the same bound bearer", rollbackStatePath, base, move.Issue)
}

func (p discoveryRollbackProof) requireFreshPhase(move rollbackMove) {
	p.t.Helper()
	var phase string
	if err := p.pool.QueryRow(p.t.Context(), `select value::text from legion_observations where project = $1 and issue_key = $2 and field = 'phase' order by observed_at desc limit 1`, discoveryProject, move.Issue).Scan(&phase); err != nil || phase != `"admitted"` {
		p.t.Fatalf("persisted rollback phase of %s = %s, error %v; want admitted from the fresh whole read", move.Issue, phase, err)
	}
	p.t.Logf("legion_observations project=%s issue=%s field=phase value=%s", discoveryProject, move.Issue, phase)
}

func (p discoveryRollbackProof) requireNoAdmittedPhase(base, issue string) {
	p.t.Helper()
	got, evidence, err := readDiscoveryIssue(p.t, base, discoveryProject, issue)
	if err != nil || !got.Configured || (got.State != nil && got.State.Phase == "admitted") {
		p.t.Fatalf("Legion detail for %s after the failed whole read = %s (%v); want a configured project with no admitted phase", issue, evidence, err)
	}
}

func (p discoveryRollbackProof) requireNoMove(move rollbackMove) {
	p.t.Helper()
	var persisted int
	err := p.pool.QueryRow(p.t.Context(), `select count(*) from legion_observations where project = $1 and issue_key = $2 and field = 'phase'`, discoveryProject, move.Issue).Scan(&persisted)
	if err != nil || persisted != 0 {
		p.t.Fatalf("fresh phase for %s without a working bound fallback: %d stored rows, error %v", move.Issue, persisted, err)
	}
}

type rollbackDaemonLauncher struct {
	binary, contract, standin, seedRepo, seedSHA, ca, brokerURL string
	subject                                                     func() string
}

func newRollbackDaemonLauncher(t *testing.T, root, binary, ca, brokerURL string, subject func() string) rollbackDaemonLauncher {
	t.Helper()
	const version = "v50.0.3"
	identity := rankRun(t, root, binary, "version")
	if !strings.Contains(identity, rollbackDaemonRevision) || !strings.Contains(identity, version) {
		t.Fatalf("release legiond version output does not identify %s at %s: %s", version, rollbackDaemonRevision, identity)
	}
	contractLine, _, _ := strings.Cut(rankRun(t, root, binary, "version", "--contracts"), "\n")
	contract, found := strings.CutPrefix(contractLine, "contract ")
	if number, err := strconv.Atoi(contract); !found || err != nil || number <= 0 {
		t.Fatalf("release legiond version --contracts did not identify its daemon API contract: %q", contractLine)
	}
	t.Logf("released daemon runtime: %s, daemon API contract %s", identity, contract)
	standin, seedRepo, seedSHA := rankStandinAndSeed(t, root, t.TempDir())
	return rollbackDaemonLauncher{binary, contract, standin, seedRepo, seedSHA, ca, brokerURL, subject}
}

func (l rollbackDaemonLauncher) start(t *testing.T, cfg config.Config) (*daemon, func()) {
	t.Helper()
	tmuxServer := "legion-" + strings.ToLower(cfg.Project)
	home := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), tmuxServer))
	wrapper, _ := standinOMP(t, home, l.contract, l.standin)
	gitRoot := filepath.Join(home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", "--depth=1", l.seedRepo, "refs/heads/main:refs/heads/main")
	proxyURL, gitHubCA := loopbackGitHub(t, gitRoot, l.seedSHA, nil)
	readCA := func(path string) string {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read fixture CA: %v", err)
		}
		return string(body)
	}
	ca := writeSecret(t, "rollback-fixture-ca.pem", readCA(l.ca)+"\n"+readCA(gitHubCA))

	socket, port := heldSocket(t)
	cfg.Port, cfg.DaemonURL = port, "http://127.0.0.1:"+strconv.Itoa(port)
	app := func(role string) map[string]string {
		token := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return map[string]string{"app_id": "1", "token_command": "printf '%s\\n' " + shellQuote(token)}
	}
	implement, review := app("implement"), app("review")
	review["app_id"] = "2"
	data, err := json.Marshal(map[string]any{
		"project": cfg.Project, "bind": cfg.Bind, "port": cfg.Port, "daemon_url": cfg.DaemonURL,
		"postgres_dsn": cfg.PostgresDSN, "state_dir": cfg.StateDir, "operator_token_file": cfg.OperatorTokenFile,
		"state_token_file": cfg.StateTokenFile, "dispatch_url": cfg.DispatchURL, "dispatch_token_broker": true,
		"dispatch_token_file": cfg.DispatchTokenFile,
		"envoy_url":           cfg.EnvoyURL, "nats_urls": cfg.NatsURLs, "admission_cap": cfg.AdmissionCap,
		"projects": map[string]any{cfg.Project: map[string]any{}}, "runtime": "tmux", "controller": "operator", "omp_invocation": wrapper,
		"github_apps": map[string]any{"implement": implement, "review": review},
	})
	if err != nil {
		t.Fatal("encode the release daemon configuration")
	}
	configFile := writeSecret(t, "legion.yaml", string(data))
	tmuxDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	env := archivedDaemonEnv(home, cfg.StateDir, tmuxDir, l.binary, wrapper, proxyURL, ca)
	if os.Getenv("LEGION_GH_PATH") == "" {
		gh, err := hosttool.Path("gh")
		if err != nil {
			t.Fatalf("resolve the released daemon's GitHub CLI: %v", err)
		}
		env = append(env, "LEGION_GH_PATH="+gh)
	}
	env = append(env, cipherclient.BrokerURLVar+"="+l.brokerURL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+l.subject(), cipherclient.KeyDirVar+"="+filepath.Dir(writeDiscoveryProofKey(t)))
	cmd := exec.Command(l.binary, "start", "--config", configFile)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = home, env, []*os.File{socket}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the pinned legiond: %v", err)
	}
	_ = socket.Close()
	exited := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); close(exited) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			stopLegion(t, cmd, exited)
			clean := exec.Command(tmuxPath, "-L", tmuxServer, "kill-server")
			clean.Env = env
			_ = clean.Run()
			if exit != nil {
				t.Errorf("pinned legiond exited: %v", exit)
			}
			if t.Failed() {
				t.Logf("pinned legiond log:\n%s", strings.ReplaceAll(logs.String(), cfg.PostgresDSN, "<scratch DSN>"))
			}
		})
	}
	t.Cleanup(stop)
	testwait.WithinPolling(t, 90*time.Second, 100*time.Millisecond, "the pinned legiond to serve /healthz", func() bool {
		select {
		case <-exited:
			t.Fatalf("pinned legiond exited before it served /healthz: %v", exit)
		default:
		}
		response, err := pollClient.Get(cfg.DaemonURL + "/healthz")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	t.Logf("released legiond pid %d returned GET /healthz HTTP 200 at %s", cmd.Process.Pid, cfg.DaemonURL)
	return &daemon{t: t, cfg: cfg, base: cfg.DaemonURL, client: &http.Client{Timeout: 10 * time.Second}}, stop
}
