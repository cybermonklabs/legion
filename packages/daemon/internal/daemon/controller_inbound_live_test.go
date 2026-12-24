//go:build e2e

package daemon

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const controllerInboundScript = "scripts/e2e/controller-inbound-rig.sh"
const controllerInboundPerson = "inbound-person@example.test"

var controllerInboundScenarios = map[string]func(*testing.T){}

func TestControllerInboundLive(t *testing.T) {
	if os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Skipf("run %s to build both checkout services", controllerInboundScript)
	}
	if len(controllerInboundScenarios) == 0 {
		t.Fatal("no controller inbound scenarios registered")
	}
	for _, name := range slices.Sorted(maps.Keys(controllerInboundScenarios)) {
		t.Run(name, controllerInboundScenarios[name])
	}
}

type controllerInboundRig struct {
	*rig
	person     controllerInboundClient
	controller claim.Token
	architect  claim.Token
	rootIssue  string
}

func prepareControllerInboundRig(t *testing.T, script, project string, at phase.Phase) *controllerInboundRig {
	t.Helper()
	issuer, identity := firstMessageIdentity(t)
	opts := rigOptions{
		script: script, model: rigModelStandin, project: project, dispatch: true, dispatchTokenFile: identity,
		dispatchEnv: []string{"DISPATCH_IDENTITY=cookie", "DISPATCH_DEV_SIGNIN=1", "DISPATCH_INSECURE_COOKIE=1"},
		listenerEnv: []string{
			"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal,
		},
	}
	r := &controllerInboundRig{rig: startRig(t, opts)}
	if r.listener == nil || r.scratch == nil || os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Fatal("the controller inbound proof needs both checkout services from scripts/e2e/lib/live-rig.sh")
	}
	r.person = controllerInboundSignIn(t, r.scratch.base)
	r.person.request(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Controller inbound " + r.cfg.Project}, http.StatusCreated, nil)
	var issue struct {
		Key string `json:"key"`
	}
	r.person.request(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": r.cfg.Project, "title": "Controller inbound root", "labels": []string{"legion"}, "repo": liveRepo,
	}, http.StatusCreated, &issue)
	if !claim.KeyOfProject(r.cfg.Project, issue.Key) {
		t.Fatalf("Dispatch created issue %q, want a root in %s", issue.Key, r.cfg.Project)
	}
	r.rootIssue = issue.Key
	r.person.request(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	r.architect = r.token(issue.Key, claim.RoleArchitect)
	r.seed(rigSeed{issue: issue.Key, phase: at, role: claim.RoleArchitect, task: "Acknowledge this root architect assignment."})
	r.cfg.DispatchURL = r.scratch.base
	r.cfg.DispatchTokenFile = r.rt.dispatchTokenFile
	r.cfg.DispatchTokenBroker = true
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerP0 = false
	serveFirstMessageGitHub(t, r.rig, issue.Key, firstMessageLiveRepository)
	r.controller = claim.ControllerToken(r.project)
	return r
}

func (r *controllerInboundRig) bootControllerInbound() {
	t := r.t
	t.Helper()
	r.boot()
	r.controllerSession()
	r.inboundRoleSession(r.architect)
	r.awaitInboundIdle(r.controller)
	r.awaitInboundIdle(r.architect)
	r.await("Dispatch to record the daemon's controller publication", time.Minute, func() bool {
		var publication struct {
			Session  *string `json:"session"`
			Revision *int64  `json:"revision"`
		}
		r.person.request(t, http.MethodGet, "/api/v2/projects/"+r.cfg.Project+"/controller", nil, http.StatusOK, &publication)
		if publication.Session != nil {
			t.Fatalf("Dispatch published a controller session for %s with controller_p0 off", r.cfg.Project)
		}
		return publication.Revision != nil
	})
}

func (r *controllerInboundRig) controllerSession() string {
	return r.inboundRoleSession(r.controller)
}

func (r *controllerInboundRig) inboundRoleSession(token claim.Token) string {
	r.t.Helper()
	session := r.registered("inbound-registration", token)
	r.await(string(token)+" to hold its live Envoy role", paneReady, func() bool {
		holder, state, err := r.roleHolder(token)
		return err == nil && holder == session && state == notify.StateLive
	})
	return session
}

func (r *controllerInboundRig) awaitInboundIdle(token claim.Token) {
	r.t.Helper()
	r.await(string(token)+" to finish its pending turns", paneReady, func() bool {
		c, ok := r.heldClaim(token)
		if !ok || c.SessionFile == "" || c.Pending != nil ||
			(c.State != string(supervise.StateIdle) && c.State != string(supervise.StateReady)) {
			return false
		}
		conn, ok := r.conn(token)
		if !ok {
			return false
		}
		ctx, cancel := context.WithTimeout(testwait.Context(r.t), 2*time.Second)
		defer cancel()
		state, err := conn.GetState(ctx)
		return err == nil && !state.IsStreaming
	})
}

type controllerInboundClient struct{ rigDispatch }

func controllerInboundSignIn(t *testing.T, base string) controllerInboundClient {
	t.Helper()
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+"/auth/_dev/signin?login="+url.QueryEscape(controllerInboundPerson), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("sign in to scratch Dispatch: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("scratch Dispatch sign-in = HTTP %d, want 302", res.StatusCode)
	}
	for _, cookie := range res.Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			return controllerInboundClient{rigDispatch{base: base, cookie: cookie, origin: base}}
		}
	}
	t.Fatal("scratch Dispatch sign-in returned no session cookie")
	return controllerInboundClient{}
}

func (r *controllerInboundRig) agent(session string) controllerInboundClient {
	r.t.Helper()
	if session == "" {
		r.t.Fatal("cannot mint a credential for an empty session")
	}
	credentials := rankCredentials{t: r.t}
	_, present := credentials.mint(ciphertest.Introspection{
		Session: session, Person: controllerInboundPerson, ProjectScope: "named", Projects: []string{r.cfg.Project},
	})
	return controllerInboundClient{rigDispatch{base: r.scratch.base, present: present}}
}

func (c controllerInboundClient) request(t *testing.T, method, path string, input any, want int, output any) {
	t.Helper()
	if err := c.call(method, path, input, output, want); err != nil {
		t.Fatal(err)
	}
}

func controllerInboundTurnWith(marker string) func(controllerInboundInput) bool {
	return func(input controllerInboundInput) bool {
		return input.StartedTurn && strings.Contains(input.Text, marker)
	}
}
