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

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// registryListener stands in for the Envoy listener as the daemon's Legion agent registry writes
// reach it: every PUT of one entry (/v1/legion/agents/sessions/<id>), every entry of a batch
// (/v1/legion/agents) and every heartbeat (/v1/legion/projects/<project>), each answered as the
// listener answers a write it stored. Every other call is answered the listener's 404 of a role no
// session holds, which the daemon reads as no holder.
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
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/legion/agents/sessions/"):
			var entry listenerwire.LegionAgentEntry
			if err := json.Unmarshal(body, &entry); err != nil {
				http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
				return
			}
			l.mu.Lock()
			l.entries = append(l.entries, entry)
			l.mu.Unlock()
			_ = json.NewEncoder(w).Encode(entry)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/legion/agents":
			var batch listenerwire.LegionAgentBatch
			if err := json.Unmarshal(body, &batch); err != nil {
				http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
				return
			}
			l.mu.Lock()
			l.entries = append(l.entries, batch.Entries...)
			l.mu.Unlock()
			_ = json.NewEncoder(w).Encode(batch)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/legion/projects/"):
			var beat listenerwire.LegionProjectRequest
			if err := json.Unmarshal(body, &beat); err != nil {
				http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
				return
			}
			l.mu.Lock()
			l.beats = append(l.beats, beat)
			l.mu.Unlock()
			_ = json.NewEncoder(w).Encode(beat)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), "reason": "unclaimed"})
		}
	}))
	t.Cleanup(l.Close)
	return l
}

// entryOf is the last entry the registry took for session, and whether it took one.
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

// answering is what the registry's last heartbeat said, and whether it took one.
func (l *registryListener) answering() (bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.beats) == 0 || l.beats[len(l.beats)-1].Answering == nil {
		return false, false
	}
	return *l.beats[len(l.beats)-1].Answering, true
}

// The daemon writes every registration it persists to the Envoy listener's Legion agent registry,
// whether or not its answer loop runs, so the registry names the agent a session is after the
// session stops: Dispatch holds a send to a stopped session by its id to the reach of the agent the
// registry names. The project's controller is such an agent, of no issue: once its agent registers,
// the registry has its entry under the token legion-<project>-controller. The daemon's heartbeat
// says its answer loop does not run, so the listener hands nothing to it. The control is the
// registry before the registration, which names no controller session.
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
	if _, written := listener.entryOf("ses_controller"); written {
		t.Fatal("the registry names ses_controller before its agent registered")
	}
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

// A claim that stopped before the daemon recorded registrations is still the daemon's record of
// whose agent each of its sessions was: at boot the daemon writes to the registry the session a
// retired claim records, the one it last abandoned, and an earlier one claim_sessions holds for it,
// each under the claim's role token, before any agent registers. The control is a name held for no
// claim, which the same boot batch leaves out.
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
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 4, State: supervise.StateRetired, Session: "ses_retired", SessionFile: "/sessions/ses_retired.jsonl",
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
