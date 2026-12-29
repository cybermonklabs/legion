package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type registryListener struct {
	*httptest.Server
	mu      sync.Mutex
	entries []listenerwire.LegionAgentEntry
	beats   []listenerwire.LegionProjectRequest
}

func newRegistryListener(t *testing.T) *registryListener {
	t.Helper()
	l := &registryListener{}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l.serveRegistryWrite(w, r) {
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), "reason": "unclaimed"})
	}))
	t.Cleanup(l.Close)
	return l
}

func (l *registryListener) serveRegistryWrite(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPut {
		return false
	}
	var stored any
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/legion/agents/sessions/"):
		var entry listenerwire.LegionAgentEntry
		if !decodeRegistryWrite(w, r, &entry) {
			return true
		}
		l.mu.Lock()
		l.entries = append(l.entries, entry)
		l.mu.Unlock()
		stored = entry
	case r.URL.Path == "/v1/legion/agents":
		var batch listenerwire.LegionAgentBatch
		if !decodeRegistryWrite(w, r, &batch) {
			return true
		}
		l.mu.Lock()
		l.entries = append(l.entries, batch.Entries...)
		l.mu.Unlock()
		stored = batch
	case strings.HasPrefix(r.URL.Path, "/v1/legion/projects/"):
		var beat listenerwire.LegionProjectRequest
		if !decodeRegistryWrite(w, r, &beat) {
			return true
		}
		l.mu.Lock()
		l.beats = append(l.beats, beat)
		l.mu.Unlock()
		stored = beat
	default:
		return false
	}
	_ = json.NewEncoder(w).Encode(stored)
	return true
}

func decodeRegistryWrite(w http.ResponseWriter, r *http.Request, record any) bool {
	body, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(body, record); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return false
	}
	return true
}

func (l *registryListener) entryOf(session string) (listenerwire.LegionAgentEntry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.entries) - 1; i >= 0; i-- {
		if l.entries[i].SessionID == session {
			return l.entries[i], true
		}
	}
	return listenerwire.LegionAgentEntry{}, false
}

func (l *registryListener) answering() (bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.beats) == 0 || l.beats[len(l.beats)-1].Answering == nil {
		return false, false
	}
	return *l.beats[len(l.beats)-1].Answering, true
}

func TestTheDaemonWritesItsControllersRegistrationToTheAgentRegistry(t *testing.T) {
	t.Parallel()
	listener := newRegistryListener(t)
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.EnvoyURL = listener.URL
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	launch := controllerLaunched(t, rt, token)
	_ = dialShim(t, record.address, launch.BootToken)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_controller", OmpSessionFile: "/sessions/controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller = %d; body %s", status, body)
	}
	testwait.Eventually(t, "the controller's entry in the agent registry", func() bool {
		_, written := listener.entryOf("ses_controller")
		return written
	})
	entry, _ := listener.entryOf("ses_controller")
	if entry.LegionProject != project || entry.Issue != "" || entry.Role != "controller" || entry.RoleToken != string(token) {
		t.Fatalf("the controller's entry = %+v; want project %s, no issue, role controller, token %s", entry, project, token)
	}
	testwait.Eventually(t, "the daemon's heartbeat in the agent registry", func() bool {
		_, beat := listener.answering()
		return beat
	})
	if answering, _ := listener.answering(); answering {
		t.Fatal("the daemon's heartbeat says its answer loop runs, want it to say none does")
	}
}

func TestTheDaemonWritesTheOperatorsControllerRegistrationToTheAgentRegistry(t *testing.T) {
	t.Parallel()
	listener := newRegistryListener(t)
	cfg := testConfig(t)
	cfg.EnvoyURL = listener.URL
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the operator's controller capability = %d; body %s", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	status, body = d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: "ses_operator_controller", OmpSessionFile: "/sessions/ses_operator_controller.jsonl",
		AgentID: "ses_operator_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the operator's controller = %d; body %s", status, body)
	}
	testwait.Eventually(t, "the operator's controller's entry in the agent registry", func() bool {
		_, written := listener.entryOf("ses_operator_controller")
		return written
	})
	entry, _ := listener.entryOf("ses_operator_controller")
	if entry.LegionProject != project || entry.Issue != "" || entry.Role != string(claim.RoleController) || entry.RoleToken != string(claim.ControllerToken(project)) {
		t.Fatalf("the operator's controller's entry = %+v; want project %s, no issue, role controller, token %s", entry, project, claim.ControllerToken(project))
	}
}

func TestTheDaemonWritesItsControllersRecordedSessionToTheAgentRegistryAtBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener := newRegistryListener(t)
	cfg := testConfig(t)
	cfg.EnvoyURL = listener.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	generation, err := st.MintController(ctx, project, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller's capability: %v", err)
	}
	if registered, err := st.RegisterController(ctx, project, generation, "ses_recorded_controller", []byte("secret"), time.Now().UTC(), api.DaemonAPIVersion()); err != nil || !registered {
		t.Fatalf("record the controller's session: registered %t, %v", registered, err)
	}
	st.Close()

	_ = startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	testwait.Eventually(t, "the recorded controller's entry in the agent registry", func() bool {
		_, written := listener.entryOf("ses_recorded_controller")
		return written
	})
	entry, _ := listener.entryOf("ses_recorded_controller")
	if entry.LegionProject != project || entry.Issue != "" || entry.Role != string(claim.RoleController) || entry.RoleToken != string(claim.ControllerToken(project)) {
		t.Fatalf("the recorded controller's entry = %+v; want project %s, no issue, role controller, token %s", entry, project, claim.ControllerToken(project))
	}
}

func TestTheDaemonWritesAStoppedClaimsSessionsToTheAgentRegistryAtBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	listener := newRegistryListener(t)
	cfg := testConfig(t)
	cfg.EnvoyURL = listener.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-5"
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 4, State: supervise.StateQueued, Session: "ses_retired", SessionFile: "/sessions/ses_retired.jsonl",
		Abandoned: supervise.AbandonedSession{Session: "ses_retired_before", SessionFile: "/sessions/ses_retired_before.jsonl", Why: "a fresh session"}}); err != nil {
		t.Fatalf("put the retired claim: %v", err)
	}
	if _, err := st.HoldSessions(ctx, project, token, supervise.RecordedHolds("ses_retired_first", "")); err != nil {
		t.Fatalf("hold the claim's first session: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values ($1, 'session', 'ses_held_for_none', '')`, project); err != nil {
		t.Fatalf("hold a session for no claim: %v", err)
	}
	st.Close()

	rt := fake.NewRuntime()
	var record built
	_ = startDaemon(t, cfg, fakeRuntime(rt, &record))
	for _, session := range []string{"ses_retired", "ses_retired_before", "ses_retired_first"} {
		testwait.Eventually(t, "the entry of "+session+" in the agent registry", func() bool {
			_, written := listener.entryOf(session)
			return written
		})
		entry, _ := listener.entryOf(session)
		if entry.LegionProject != project || entry.Issue != issue || entry.Role != string(claim.RoleImplementer) || entry.RoleToken != string(token) {
			t.Fatalf("the entry of %s = %+v; want project %s, issue %s, role implementer, token %s", session, entry, project, issue, token)
		}
	}
	if entry, written := listener.entryOf("ses_held_for_none"); written {
		t.Fatalf("the registry took %+v for a session held for no claim; want no entry", entry)
	}
}
