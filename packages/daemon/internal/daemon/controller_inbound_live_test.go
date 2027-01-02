//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const controllerInboundScript = "scripts/e2e/controller-inbound-rig.sh"
const controllerInboundPerson = scratchBrokerOperator

//nolint:paralleltest // startRig calls fixtureenv.Live, which changes the process environment.
func TestControllerInboundLive(t *testing.T) {
	if os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Skipf("run %s to build both checkout services", controllerInboundScript)
	}
	t.Run("keep-addressed-contact", func(t *testing.T) {
		r := startControllerInboundRig(t, controllerInboundScript, "INBOUNDA", nil)
		r.keepAddressedContact()
	})
	t.Run("search-intake-send-time", func(t *testing.T) {
		r := startControllerInboundRig(t, controllerInboundScript, "INTAKE", nil)
		r.searchIntakeSendTime()
	})
}

type controllerInboundRig struct {
	*rig
	person            controllerInboundClient
	controller        claim.Token
	architect         claim.Token
	rootIssue         string
	brokerListenerURL string
}

func startControllerInboundRig(t *testing.T, script, project string, shared *controllerInboundRig, controllerTopics ...string) *controllerInboundRig {
	t.Helper()
	opts := rigOptions{script: script, model: rigModelStandin, project: project}
	var forward atomic.Pointer[httputil.ReverseProxy]
	var listenerEdge *httptest.Server
	if shared == nil {
		issuer, identity := firstMessageIdentity(t)
		opts.dispatch = true
		opts.dispatchTokenFile = identity
		opts.dispatchEnv = []string{"DISPATCH_IDENTITY=cookie", "DISPATCH_DEV_SIGNIN=1", "DISPATCH_INSECURE_COOKIE=1"}
		if script == controllerFeedProof {
			opts.dispatchEnv = append(opts.dispatchEnv, "DISPATCH_CONTROLLER_FEED_WRITES=on")
		}
		opts.listenerEnv = []string{
			"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal,
		}
		if script == controllerInboundScript {
			listenerEdge = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if proxy := forward.Load(); proxy != nil {
					proxy.ServeHTTP(w, req)
					return
				}
				http.Error(w, "the listener has not started", http.StatusServiceUnavailable)
			}))
			t.Cleanup(listenerEdge.Close)
			broker := sharedScratchBroker()
			opts.listenerEnv = append(opts.listenerEnv,
				"ENVOY_AGENT_SECRETS_URL="+broker.url,
				"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+broker.accountFile,
				"ENVOY_PUBLIC_URL="+listenerEdge.URL,
			)
		}
		if window := os.Getenv("CONTROLLER_INBOUND_SESSION_LIVE_WINDOW"); window != "" {
			opts.listenerEnv = append(opts.listenerEnv, "ENVOY_SESSION_LIVE_WINDOW="+window)
			opts.dispatchEnv = append(opts.dispatchEnv, "ENVOY_SESSION_LIVE_WINDOW="+window)
		}
		// Task E (INFRA-9487 plan, production-intended settings): c-silence runs with the controller delivery gate on
		// for Dispatch and the listener. CONTROLLER_INBOUND_DELIVERY_GATE=off is a diagnostic only.
		if gate := os.Getenv("CONTROLLER_INBOUND_DELIVERY_GATE"); gate != "off" {
			opts.dispatchEnv = append(opts.dispatchEnv, "DISPATCH_CONTROLLER_DELIVERY_GATE=on")
			opts.listenerEnv = append(opts.listenerEnv, "DISPATCH_CONTROLLER_DELIVERY_GATE=on")
			t.Log("production-intended settings: DISPATCH_CONTROLLER_DELIVERY_GATE=on for scratch Dispatch and the listener")
		}
	} else {
		opts.shared = shared.rig
	}
	r := &controllerInboundRig{rig: startRig(t, opts)}
	if r.listener == nil || r.scratch == nil || os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Fatal("the controller inbound proof needs both checkout services from scripts/e2e/lib/live-rig.sh")
	}
	if listenerEdge != nil {
		upstream, err := url.Parse(r.listenerURL)
		if err != nil {
			t.Fatal(err)
		}
		forward.Store(httputil.NewSingleHostReverseProxy(upstream))
		r.brokerListenerURL = listenerEdge.URL
	}
	if listenerEdge != nil && os.Getenv("CONTROLLER_INBOUND_NATIVE_TASK") != "off" {
		// Task E (INFRA-9487 plan N1): the fifth agent input is B's native task route, which starts a task only in a
		// recipient registered with its own session's broker key. The controller pane takes a broker DPoP credential (the
		// scratch broker's machine trade) through the listener's public origin in place of the listener bearer.
		edge, identity := listenerEdge.URL, sharedScratchBroker().withDaemonIdentity(nil)
		r.rt.paneOverrides = func(token claim.Token) []string {
			if token != r.controller {
				return nil
			}
			return append(slices.Clone(identity), "ENVOY_URL="+edge, "ENVOY_TOKEN_FILE=", "ENVOY_TOKEN=")
		}
		t.Logf("native task route: controller panes take a broker DPoP credential through %s", edge)
	}
	if shared == nil {
		r.person = controllerInboundSignIn(t, r.scratch.base)
	} else {
		r.person = shared.person
	}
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
	r.seed(rigSeed{issue: issue.Key, phase: phase.Admitted, role: claim.RoleArchitect, task: "Acknowledge this root architect assignment."})
	r.cfg.DispatchURL = r.scratch.base
	r.cfg.DispatchTokenFile = r.rt.dispatchTokenFile
	r.cfg.DispatchTokenBroker = true
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	r.cfg.ControllerP0 = false
	serveFirstMessageGitHub(t, r.rig, issue.Key, firstMessageLiveRepository)
	r.controller = claim.ControllerToken(r.project)
	if len(controllerTopics) != 0 {
		roleTopics, err := json.Marshal(map[string][]string{string(r.controller): controllerTopics})
		if err != nil {
			t.Fatal(err)
		}
		r.rt.claimEnvironment = func(token claim.Token) []string {
			if token != r.controller {
				return nil
			}
			return []string{"ENVOY_ROLE_TOPICS=" + string(roleTopics)}
		}
	}
	r.boot()
	session := r.controllerSession()
	if len(controllerTopics) != 0 {
		r.await("the listener to record the controller's test follows", paneReady, func() bool {
			row, found, err := r.sessionRow(session)
			if err != nil || !found {
				return false
			}
			var subscribed struct {
				Topics []string `json:"topics"`
			}
			if err := json.Unmarshal(row.raw, &subscribed); err != nil {
				t.Fatalf("read the followed topics of %s: %v", session, err)
			}
			for _, topic := range controllerTopics {
				if !slices.Contains(subscribed.Topics, topic) {
					return false
				}
			}
			return true
		})
	}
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
	return r
}

// sendInboundAgentTask is the fifth agent input of c-silence (INFRA-9487 plan N1): B's native route,
// envoy_send(..., delivery: "task"), which the listener serves at listenerwire.TaskSendPath. The sender is an
// enrolled agent's own session with a broker DPoP credential; the receipt must name delivery "task" (a task the
// claimed controller's exact session started), not the ordinary-message fallback.
func (r *controllerInboundRig) sendInboundAgentTask(t *testing.T, source, target, marker string) error {
	t.Helper()
	if r.brokerListenerURL == "" || source == "" || target == "" || source == target {
		return fmt.Errorf("the native task needs a broker origin and two distinct session IDs, got %q and %q", source, target)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	token := sharedScratchBroker().mintEnrolled(source, keyThumbprint(t, key))
	client := &http.Client{Timeout: 45 * time.Second, Transport: &signedNoticeTransport{token: token, next: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}}
	body, err := json.Marshal(listenerwire.TaskSendRequest{
		SourceSession: source, TargetSession: target, Message: marker, CallID: "task-e-" + marker, Delivery: listenerwire.TaskMode,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.brokerListenerURL+listenerwire.TaskSendPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("native task %s to %s: %w", marker, target, err)
	}
	defer response.Body.Close()
	reply, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("native task %s to %s from the bound agent returned %d: %s", marker, target, response.StatusCode, reply)
	}
	var receipt listenerwire.TaskReceipt
	if err := json.Unmarshal(reply, &receipt); err != nil {
		return fmt.Errorf("native task %s to %s: receipt %s: %w", marker, target, reply, err)
	}
	if receipt.Delivery != listenerwire.TaskMode || receipt.Recipient != target {
		return fmt.Errorf("native task %s from enrolled %s to controller %s: receipt delivery=%s recipient=%s, want delivery=task to the claimed controller (a message fallback starts no task)",
			marker, source, target, receipt.Delivery, receipt.Recipient)
	}
	t.Logf("native task %s from enrolled %s to controller %s: receipt delivery=task task=%s", marker, source, target, receipt.TaskID)
	return nil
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
		if !ok || c.SessionFile == "" || c.Pending != nil {
			return false
		}
		stored := storedClaimState(r.t, r.st.Pool(), token)
		if stored != supervise.StateIdle && stored != supervise.StateReady {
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
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		r.t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, r.cfg.Project, false, keyThumbprint(r.t, key))
	transport := &signedNoticeTransport{token: token, next: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return controllerInboundClient{rigDispatch{base: r.scratch.base, transport: transport}}
}

func (c controllerInboundClient) request(t *testing.T, method, path string, input any, want int, output any) {
	t.Helper()
	if err := c.call(method, path, input, output, want); err != nil {
		t.Fatal(err)
	}
}
