//go:build e2e

// The rig of dispatch://INFRA-4425's checks K2, K3 and K4, and of dispatch://INFRA-4799's C2:
// every Dispatch client a Legion deployment runs, writing with a credential the secrets broker
// issued, and a tool's reads through `dispatch proxy`, against a real broker, a real Dispatch and
// the real clients. scripts/e2e/dispatch-broker.sh runs it.
//
// Nothing of the credential path is stood in for. The broker is packages/envoy's own
// (ciphertest.NewRig, its real handlers on a real Postgres), with the exchange accounts that rig
// lists. Dispatch is the real server this checkout builds (startScratchDispatchOn), on a database of
// its own, reading each broker token back through that broker's introspection with the token of
// the account the rig lists for Dispatch (DISPATCH_AGENT_SECRETS_URL and
// DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE). As in production, the clients call Dispatch at one
// address and Dispatch's DISPATCH_SERVER_URL names another: every client calls a recording proxy
// in front of Dispatch, DISPATCH_SERVER_URL is a public-looking origin nothing dials, and
// DISPATCH_PROOF_ORIGINS names the proxy's address, so a proof's htu names an origin Dispatch was
// told it is reached at. The proxy is the run's request log: each request's time, route,
// Authorization scheme, a digest of its token and the answer's status and code. Each broker token
// it sees is read back once at the broker's introspection (ciphertest.Rig.Introspect), for the
// expiry the tables print beside the write.
//
// What is stood in for lies outside the credential path, each as the real one with nothing to
// report answers, but for one role. The Envoy listener Dispatch delivers a message through knows
// no session (rigListener), so a person's direct message to a role's session is recorded for that
// session, which is what lets the role reply to it with a picture. It names one role's holder,
// rigDaemonRole's: P's daemon's own session, so a person's message to that role and a mention of
// it are each recorded for the one session the daemon's broker token proves, which is what lets
// the daemon reply to each. GitHub knows no installation of Dispatch's GitHub App (rigGitHub),
// whose key is a throwaway made for the run, so the daemon's read of whether the App is installed
// is answered false rather than refused for want of an App.
//
// The clients are the real ones. The daemon's is t-4's boot (dispatchCredential, with the pod
// identity of the rig's DaemonExchangeAccount in a token file of its own) and the client it builds,
// internal/dispatch's HTTPClient. A role is an ExchangeRolesAccount pod whose session the
// daemon's own account registered at the broker with the thumbprint of the role's key, a key.pem
// written as `agent-secrets keygen` writes one; its environment is the DISPATCH_ and AGENT_SECRETS_
// variables the launch golden pod-with-dispatch-broker.json names, read from that file and filled
// with the rig's values, so the rig and the launch cannot drift apart. The `dispatch` command is
// packages/envoy-client/bin/dispatch.ts under bun in that environment, and the long-lived clients
// are scripts/e2e/dispatch-broker-clients.ts: one process holding the client the `dispatch`
// command builds and the client the pi-envoy plugin builds. C2's tool is a Python standard-library
// client the test writes (proxyClient), which `dispatch proxy` runs as its command.
//
// Each test writes its tables to TMPDIR and logs the file's path.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The rig's two projects: P, which every account of the rig's exchange names but one, and Q, the
// project of that one, OtherProjectAccount. Both are Dispatch projects the rig makes.
const (
	rigP = ciphertest.ExchangeProject
	rigQ = ciphertest.OtherProject
)

// rigServerURL is the rig's Dispatch's DISPATCH_SERVER_URL: a public-looking origin nothing
// dials, as a deployed Dispatch's public origin is one no pod calls.
const rigServerURL = "https://dispatch.example"

// rigUnlistedAccount is a ServiceAccount no entry of the rig's exchange lists, whose subject token
// the broker refuses for good: K3's refusal.
const rigUnlistedAccount = "system:serviceaccount:example-ns:not-listed"

// rigCheck is the check of P's issue's Verification document a role records its result on, and
// rigCommit the commit it records.
const (
	rigCheck  = "k4-rig"
	rigCommit = "4425f00d4425f00d4425f00d4425f00d4425f00d"
)

// dispatchBrokerRig is one run of the rig: the broker, Dispatch behind the recording proxy, and the
// issues of P and Q the writes address.
type dispatchBrokerRig struct {
	t    *testing.T
	root string
	dir  string
	// broker is the real broker. dispatch is the real Dispatch, which only the setup below calls
	// directly; every client calls it through proxy.
	broker   *ciphertest.Rig
	dispatch *scratchDispatch
	proxy    *recordingProxy
	// url is the proxy's address, the one every client calls and DISPATCH_PROOF_ORIGINS names;
	// outside is a second address of the same proxy, which no origin of Dispatch's names.
	url, outside string
	// registrar is the file holding DaemonAccount's login token, which registers a role's session.
	registrar string
	// pIssue is the issue of P every role write addresses, pDaemon the one the daemon's own
	// writes address, and qIssue an issue of Q.
	pIssue, pDaemon, qIssue string
	// launch is the DISPATCH_ and AGENT_SECRETS_ variables the launch golden names, with its
	// values.
	launch map[string]string
	// tokens is what the broker's introspection answered for each broker token the proxy saw, by
	// its digest, read while that token was live.
	tokens map[string]rigToken
	// documentsOfP holds the IDs of P's issue documents and files, so names can classify reads
	// of /api/v1/artifacts/{id} and /api/v2/artifacts/{id}.
	// K4 fills it once the run with P's tokens is over.
	documentsOfP map[string]bool
	// direct is the HTTP client of the rig's own setup, outside the proxy.
	direct *http.Client
	// cookie is set only by the integrated browser fixture's real dev sign-in.
	cookie *http.Cookie
	// bun runs the dispatch command and the clients' driver (hosttool.Path).
	bun string
}

// rigToken is what the broker's introspection answers for one of its access tokens
// (ciphertest.Introspection).
type rigToken ciphertest.Introspection

// expiry is when the token stops being live, the zero time where the broker named none.
func (k rigToken) expiry() time.Time {
	if k.ExpiresAt == 0 {
		return time.Time{}
	}
	return time.Unix(k.ExpiresAt, 0)
}

// newDispatchBrokerRig starts the broker with access tokens that live lifetime, Dispatch behind
// the proxy, and the projects and issues. A prerequisite that is missing fails the test, never
// skips it: ciphertest.NewRig skips without BROKER_TEST_DATABASE_URL and testdb without
// LEGION_TEST_PG_DSN, and a skip reads as a pass.
func newDispatchBrokerRig(t *testing.T, lifetime time.Duration) *dispatchBrokerRig {
	t.Helper()
	return newDispatchBrokerRigWithSettings(t, lifetime, "", false)
}

// newDispatchBrokerRigWithSettings retains the real broker and scratch Dispatch.
// Callers can enable the actual event bus and seed only the rig's Force start owner.
func newDispatchBrokerRigWithSettings(t *testing.T, lifetime time.Duration, natsURL string, forceStartOwner bool) *dispatchBrokerRig {
	return newDispatchBrokerRigConfigured(t, lifetime, natsURL, forceStartOwner, false)
}

func newDispatchBrokerRigConfigured(t *testing.T, lifetime time.Duration, natsURL string, forceStartOwner, browser bool) *dispatchBrokerRig {
	t.Helper()
	for _, name := range []string{"BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN"} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is unset: the rig fails rather than skips without it (scripts/e2e/dispatch-broker.sh sets BROKER_TEST_DATABASE_URL to LEGION_TEST_PG_DSN)", name)
		}
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the dispatch command and the clients' driver run under bun: %v", err)
	}
	// testbuild.RootEnv names another checkout to build Dispatch from and run the clients out of,
	// as the handoff records proof reads it; unset, the checkout is four directories up.
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(root, "node_modules")); err != nil || !info.IsDir() {
		t.Fatalf("%s is missing: run `bun install` at the checkout's root (scripts/e2e/dispatch-broker.sh does)", filepath.Join(root, "node_modules"))
	}
	r := &dispatchBrokerRig{
		t: t, root: root, dir: t.TempDir(), launch: launchVariables(t), tokens: map[string]rigToken{},
		direct: &http.Client{Timeout: 30 * time.Second}, bun: bun,
	}
	r.broker = ciphertest.NewRig(t, ciphertest.WithAccessLifetime(lifetime))
	r.proxy = newRecordingProxy()
	at := httptest.NewServer(r.proxy.at("proxy"))
	t.Cleanup(at.Close)
	outside := httptest.NewServer(r.proxy.at("outside"))
	t.Cleanup(outside.Close)
	r.url, r.outside = at.URL, outside.URL
	listener := httptest.NewServer(http.HandlerFunc(rigListener))
	t.Cleanup(listener.Close)
	github := httptest.NewServer(http.HandlerFunc(rigGitHub))
	t.Cleanup(github.Close)
	settings := scratchDispatchOptions{root: root, natsURL: natsURL, env: []string{
		"DISPATCH_SERVER_URL=" + rigServerURL,
		"DISPATCH_AGENT_SECRETS_URL=" + r.broker.URL,
		// UIToken is the token of the account the rig's BROKER_API_ACCOUNTS lists as the caller
		// "dispatch" (ciphertest's APIAccount): the account Dispatch presents to the broker.
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + r.file("dispatch-account-token", r.broker.UIToken),
		"DISPATCH_PROOF_ORIGINS=" + r.url,
		"ENVOY_URL=" + listener.URL,
		"DISPATCH_APP_CLIENT_ID=Iv1.rig",
		"DISPATCH_APP_PEM_B64=" + rigAppKey(t),
		"DISPATCH_GITHUB_API_BASE=" + github.URL,
	}}
	if forceStartOwner {
		settings.env = append(settings.env, "DISPATCH_FORCE_START_OWNER="+r.broker.Operator)
	}
	if browser {
		settings.host = strings.TrimPrefix(r.url, "http://")
		r.proxy.preserveHost = true
		settings.env = append(settings.env,
			"DISPATCH_IDENTITY=cookie", "DISPATCH_IDENTITY_HEADER_TRUSTED=",
			"DISPATCH_DEV_SIGNIN=1", "DISPATCH_SERVER_URL="+r.url,
			"DISPATCH_INSECURE_COOKIE=1",
			"DISPATCH_OIDC_ISSUER="+r.broker.PodIssuerURL(),
			"DISPATCH_OIDC_AUDIENCE="+r.broker.PodAudience(),
			"DISPATCH_DEV_SIGNIN_SHARED_KEY="+uuid.NewString())
	}
	r.dispatch = startScratchDispatchOn(t, settings)
	r.proxy.forward(r.dispatch.base)
	if browser {
		signin := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, err := signin.Get(r.url + "/auth/_dev/signin?login=" + url.QueryEscape(r.broker.Operator))
		if err != nil {
			t.Fatal("the fixture's cookie sign-in failed")
		}
		response.Body.Close()
		for _, cookie := range response.Cookies() {
			if cookie.Name == "dsession" {
				r.cookie = cookie
			}
		}
		if response.StatusCode != http.StatusFound || r.cookie == nil {
			t.Fatal("the fixture's real sign-in issued no session cookie")
		}
	}
	r.registrar = r.file("daemon-account-token", r.broker.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour))
	r.setUp()
	t.Logf("broker %s; Dispatch %s (DISPATCH_SERVER_URL %s), reached through the proxy %s, which DISPATCH_PROOF_ORIGINS names, and %s, which it does not; issues %s and %s of %s, %s of %s",
		r.broker.URL, r.dispatch.base, rigServerURL, r.url, r.outside, r.pIssue, r.pDaemon, rigP, r.qIssue, rigQ)
	return r
}

// launchVariables is every DISPATCH_ and AGENT_SECRETS_ variable the launch golden
// pod-with-dispatch-broker.json (t-5) names, with its value there: the environment a role starts
// with under dispatch_token_broker, read from that file so the rig cannot drift from the launch.
func launchVariables(t *testing.T) map[string]string {
	t.Helper()
	path := filepath.Join("..", "runtime", "sandbox", "testdata", "golden", "pod-with-dispatch-broker.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the launch golden: %v", err)
	}
	var golden struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatalf("decode the launch golden %s: %v", path, err)
	}
	launch := map[string]string{}
	for name, value := range golden.Env {
		if strings.HasPrefix(name, "DISPATCH_") || strings.HasPrefix(name, "AGENT_SECRETS_") {
			launch[name] = value
		}
	}
	if len(launch) == 0 {
		t.Fatalf("the launch golden %s names no DISPATCH_ or AGENT_SECRETS_ variable", path)
	}
	return launch
}

// rigDaemonRole is the one role the rig's listener names a holder for (rigListener): P's daemon's
// own session, live. A person's message to the role and a mention of it are each delivered to that
// session, the one session the daemon's broker token proves, so the daemon may answer each as
// itself (K4's ReplyToMessage and ReplyToComment). No route to the session itself serves: a
// session route's id holds letters, digits, _ and - alone (model.ParseRoute, sessionRoutePattern),
// and the daemon's session, legion-daemon:P, holds a colon, so Dispatch refuses a direct message to
// it 400 MESSAGE_INPUT and a mention of it 400 MENTION_INPUT.
const rigDaemonRole = "rig-daemon-answers"

// rigListener stands in for the Envoy listener Dispatch delivers a message through, answering as
// one that knows no session: its two list reads (GET /v1/sessions, GET /v1/interests/) are
// empty, and every other route, the per-session read among them, is 404. Dispatch reads that 404
// as "no live session <id>" and records the attempt for the session its route names
// (resolveDeliveryTarget, internal/dispatch/api/envoy_resolve.go), so that session may reply to
// it (replyMessage), where a listener nothing answers records the attempt for no session at all.
// The one exception is the lookup of rigDaemonRole (GET /v1/roles/<role>), answered as the
// listener answers a role whose holder is live, naming P's daemon's session, which takes steer.
// Dispatch records the attempt of a message to that role, or of a mention of it, for that session,
// and its send then fails, since the rig's Dispatch presents no identity to the listener; the
// attempt keeps its session, which the daemon's reply names.
func rigListener(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/v1/sessions" || r.URL.Path == "/v1/interests/"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+rigDaemonRole:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": rigDaemonRole, "holder": dispatch.DaemonSession(rigP), "holder_state": "live",
			"title": "the daemon of " + rigP, "capabilities": []string{"steer"},
		})
	default:
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}
}

// rigGitHub stands in for GitHub's API under Dispatch's GitHub App, answering as GitHub answers an
// App installed on no repository: 404 for every route, the installation lookup among them, which
// Dispatch reads as an App that is not installed (githubapp.Client.Installed).
func rigGitHub(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

// rigAppKey is a throwaway GitHub App private key made for the run, as the base64 of its PEM
// (DISPATCH_APP_PEM_B64): every App call Dispatch makes is signed with it and goes to rigGitHub.
func rigAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// file writes content to a file of the run's own named name, 0600, and answers its path.
func (r *dispatchBrokerRig) file(name, content string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// rigSetupActor is the session the rig's own setup names as its actor under the shared token.
var rigSetupActor = map[string]string{"kind": "session", "id": "rig-setup"}

// setUp makes the projects and the issues with the scratch server's shared agent token, after
// the person every token of the rig acts for has signed in once, since a project's default
// assignee must be a person who has. P's issue carries a spec with one requirement and a
// Verification document with the check a role records its result on.
func (r *dispatchBrokerRig) setUp() {
	r.t.Helper()
	r.call(http.MethodGet, "/api/v1/whoami", true, nil, http.StatusOK, nil)
	for _, project := range []struct{ key, name string }{{rigP, "The rig's project P"}, {rigQ, "The rig's project Q"}} {
		r.call(http.MethodPost, "/api/v1/projects", false, map[string]any{
			"key": project.key, "name": project.name, "default_assignee": r.broker.Operator, "actor": rigSetupActor,
		}, http.StatusCreated, nil)
	}
	r.pIssue = r.createIssue(rigP, "Every write a role makes on its own issue",
		"The issue every role write of the rig addresses.\n\n:::requirement{#r1}\nA role writes every kind with its own token.\n:::\n")
	r.pDaemon = r.createIssue(rigP, "The daemon's own reads and writes on an issue of its project", "")
	r.qIssue = r.createIssue(rigQ, "An issue of the other project", "")
	r.call(http.MethodPost, "/api/v1/issues/"+r.pIssue+"/artifacts", false, map[string]any{
		"name": "verification.md", "actor": rigSetupActor,
		"content": fmt.Sprintf("How %s is proved.\n\n:::check{#%s serves=\"dispatch://%s/spec#b-r1\" surface=\"api\" run=\"bash scripts/e2e/dispatch-broker.sh\" negative_control=\"A token of another session is refused 403 SESSION_SCOPE on an upload into the conversation of this role.\"}\nA role records a result with its own token.\n:::\n",
			r.pIssue, rigCheck, r.pIssue),
	}, http.StatusCreated, nil)
}

// createIssue creates an issue of project titled title, with spec when it is not empty, and
// answers its key.
func (r *dispatchBrokerRig) createIssue(project, title, spec string) string {
	r.t.Helper()
	body := map[string]any{"project": project, "title": title, "actor": rigSetupActor}
	if spec != "" {
		body["spec"] = spec
	}
	var created struct {
		Key string `json:"key"`
	}
	r.call(http.MethodPost, "/api/v1/issues", false, body, http.StatusCreated, &created)
	if created.Key == "" {
		r.t.Fatalf("Dispatch created the issue %q with no key", title)
	}
	return created.Key
}

// call sends one request to Dispatch directly, outside the proxy, as the person every token of
// the rig acts for (person) or with the shared agent token, and requires want.
func (r *dispatchBrokerRig) call(method, path string, person bool, body any, want int, into any) {
	r.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, r.dispatch.base+path, reader)
	if err != nil {
		r.t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if person {
		if r.cookie != nil {
			request.AddCookie(r.cookie)
			request.Header.Set("Origin", r.url)
			request.URL, err = url.Parse(r.url + path)
			if err != nil {
				r.t.Fatal(err)
			}
		} else {
			request.Header.Set("X-Dispatch-User", r.broker.Operator)
		}
	} else {
		request.Header.Set("Authorization", "Bearer "+r.dispatch.token)
	}
	if r.dispatch.host != "" {
		request.Host = r.dispatch.host
	}
	response, err := r.direct.Do(request)
	if err != nil {
		r.t.Fatalf("Dispatch %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatalf("read Dispatch's answer to %s %s: %v", method, path, err)
	}
	if response.StatusCode != want {
		r.t.Fatalf("Dispatch %s %s = %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			r.t.Fatalf("decode Dispatch's answer to %s %s: %v", method, path, err)
		}
	}
}

// askID is the id of the ask on issue whose question starts with question.
func (r *dispatchBrokerRig) askID(issue, question string) string {
	r.t.Helper()
	var asks []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
	}
	r.call(http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", false, nil, http.StatusOK, &asks)
	for _, ask := range asks {
		if strings.HasPrefix(ask.Question, question) {
			return ask.ID
		}
	}
	r.t.Errorf("%s holds no ask whose question starts %q", issue, question)
	return ""
}

// artifacts is the id of every document and file of issue, by its name and by its slug.
func (r *dispatchBrokerRig) artifacts(issue string) map[string]string {
	r.t.Helper()
	var listed []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	r.call(http.MethodGet, "/api/v1/issues/"+issue+"/artifacts", false, nil, http.StatusOK, &listed)
	ids := map[string]string{}
	for _, artifact := range listed {
		ids[artifact.Name], ids[artifact.Slug] = artifact.ID, artifact.ID
	}
	return ids
}

// directMessage is a message the person sends session in its own conversation, which belongs to
// no issue, as the Agents page sends one; a role's reply to it carries its pictures into that
// conversation. The rig's listener knows no session (rigListener), so the delivery attempt fails
// "no live session" for that session, which a reply of that session does not read.
func (r *dispatchBrokerRig) directMessage(session string) string {
	r.t.Helper()
	var message struct {
		ID string `json:"id"`
	}
	r.call(http.MethodPost, "/api/v1/agents/"+session+"/messages", true, map[string]any{
		"body": "Send me a picture of what you see.", "delivery": "btw",
	}, http.StatusCreated, &message)
	if message.ID == "" {
		r.t.Fatalf("Dispatch answered the message to %s with no id", session)
	}
	return message.ID
}

// rigDelivery is one delivery attempt as a message's or a comment's answer lists it: the route a
// mention's attempt went to (a message's names none), its number, the session Dispatch recorded it
// for ("" for none) and its state.
type rigDelivery struct {
	Target    string `json:"target"`
	Attempt   int    `json:"attempt"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
}

// roleMessage is a message the person posts on issue to rigDaemonRole, and the number of its first
// delivery attempt, which Dispatch recorded for P's daemon's session (rigListener). Dispatch
// answers the message once that attempt has settled, so the answer names the attempt as it stays.
func (r *dispatchBrokerRig) roleMessage(issue string) (string, int) {
	r.t.Helper()
	daemon := dispatch.DaemonSession(rigP)
	var message struct {
		ID         string        `json:"id"`
		Deliveries []rigDelivery `json:"deliveries"`
	}
	r.call(http.MethodPost, "/api/v1/issues/"+issue+"/messages", true, map[string]any{
		"body": "Which commit does this run stand on?", "target": "role:" + rigDaemonRole, "delivery": "steer",
	}, http.StatusCreated, &message)
	if message.ID == "" || len(message.Deliveries) != 1 || message.Deliveries[0].SessionID != daemon {
		r.t.Fatalf("Dispatch answered the message to role:%s on %s with %+v, want an id and one attempt recorded for %s", rigDaemonRole, issue, message, daemon)
	}
	return message.ID, message.Deliveries[0].Attempt
}

// roleMention is a comment the person posts on issue mentioning rigDaemonRole, with the mention's
// target and the number of its first delivery attempt, once that attempt has settled recorded for
// P's daemon's session (rigListener). Dispatch sends a mention after it answers the comment, and
// the send's settle appends a comment.delivery receipt to the issue's event log, so the wait also
// keeps that event from landing between a later read of the issue and a write fenced on that read.
func (r *dispatchBrokerRig) roleMention(issue string) (string, string, int) {
	r.t.Helper()
	target, daemon := "role:"+rigDaemonRole, dispatch.DaemonSession(rigP)
	var comment struct {
		ID         string        `json:"id"`
		Deliveries []rigDelivery `json:"deliveries"`
	}
	r.call(http.MethodPost, "/api/v1/issues/"+issue+"/comments", true, map[string]any{
		"body": "Which branch does this run stand on?", "mentions": []map[string]string{{"target": target}},
	}, http.StatusCreated, &comment)
	if comment.ID == "" || len(comment.Deliveries) != 1 || comment.Deliveries[0].Target != target {
		r.t.Fatalf("Dispatch answered the comment mentioning %s on %s with %+v, want an id and one attempt for that mention", target, issue, comment)
	}
	attempt := comment.Deliveries[0].Attempt
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var read struct {
			Comment struct {
				Deliveries []rigDelivery `json:"deliveries"`
			} `json:"comment"`
		}
		r.call(http.MethodGet, "/api/v1/comments/"+comment.ID, true, nil, http.StatusOK, &read)
		for _, delivery := range read.Comment.Deliveries {
			if delivery.Target != target || delivery.Attempt != attempt || delivery.State == "pending" {
				continue
			}
			if delivery.SessionID != daemon {
				r.t.Fatalf("attempt %d of the mention of %s in comment %s settled %s for session %q, want it recorded for %s", attempt, target, comment.ID, delivery.State, delivery.SessionID, daemon)
			}
			return comment.ID, target, attempt
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("attempt %d of the mention of %s in comment %s had not settled two minutes after the comment: %+v", attempt, target, comment.ID, read.Comment.Deliveries)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// picture is a PNG of the run's own, which a conversation's upload carries.
func (r *dispatchBrokerRig) picture() string {
	r.t.Helper()
	path := filepath.Join(r.dir, "picture.png")
	if _, err := os.Stat(path); err == nil {
		return path
	}
	canvas := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := range 4 {
		for y := range 4 {
			canvas.Set(x, y, color.RGBA{R: uint8(60 * x), G: uint8(60 * y), B: 160, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, canvas); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// during runs do and answers every request the proxy recorded while it ran, reading each broker
// token those requests carried back at the broker's introspection while the token is live.
func (r *dispatchBrokerRig) during(do func()) []proxyRecord {
	r.t.Helper()
	mark := r.proxy.count()
	do()
	records := r.proxy.since(r.t, mark)
	for _, record := range records {
		if record.Scheme == "DPoP" {
			r.introspect(record.Token)
		}
	}
	return records
}

// introspect asks the broker what the token of digest is (ciphertest.Rig.Introspect). A token
// already read is not read again.
func (r *dispatchBrokerRig) introspect(digest string) rigToken {
	r.t.Helper()
	if known, ok := r.tokens[digest]; ok {
		return known
	}
	token := rigToken(r.broker.Introspect(r.t, r.proxy.token(digest)))
	r.tokens[digest] = token
	return token
}

// rigRole is one role in an issue pod: its session, its pod, its home, the agent-secrets key
// directory holding its key.pem, and the file holding its pod's subject token for the exchange.
type rigRole struct {
	name, session, pod    string
	home, keyDir, subject string
	key                   *ecdsa.PrivateKey
}

// newRole makes a role's directories and its key, written as `agent-secrets keygen` writes one: a
// PKCS#8 P-256 PEM named key.pem, 0600, in a 0700 directory.
func (r *dispatchBrokerRig) newRole(name, session, pod string) *rigRole {
	r.t.Helper()
	dir := filepath.Join(r.dir, "roles", name)
	role := &rigRole{
		name: name, session: session, pod: pod, home: filepath.Join(dir, "home"),
		keyDir: filepath.Join(dir, "agent-secrets"), subject: filepath.Join(dir, "exchange-token"),
	}
	for _, made := range []string{role.home, role.keyDir} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			r.t.Fatal(err)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		r.t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(role.keyDir, cipherclient.RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		r.t.Fatal(err)
	}
	role.key = key
	return role
}

// writeSubject writes token as the role's pod's subject token, where the kubelet projects it.
func (role *rigRole) writeSubject(t *testing.T, token string) {
	t.Helper()
	if err := os.WriteFile(role.subject, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// registeredRole is a role of an ExchangeRolesAccount pod of P, whose session the daemon's own
// account registered for that pod at the broker with the thumbprint of the role's key
// (RegisterPodSession), as internal/cipher/contract_test.go registers one.
func (r *dispatchBrokerRig) registeredRole(name string) *rigRole {
	r.t.Helper()
	suffix := strings.ToLower(randomSuffix(r.t)[:6])
	role := r.newRole(name, "rig-"+name+"-"+suffix, "rig-pod-"+name+"-"+suffix)
	thumbprint := keyThumbprint(r.t, role.key)
	registrar := &cipher.Client{URL: r.broker.URL, TokenFile: r.registrar}
	podToken := r.broker.MintAccountPodToken(r.t, ciphertest.ExchangeRolesAccount, role.pod, time.Hour)
	if _, err := registrar.RegisterPodSession(context.Background(), role.pod, podToken, role.session, thumbprint, 1); err != nil {
		r.t.Fatalf("the daemon's registration of %s for %s: %v", role.session, role.pod, err)
	}
	role.writeSubject(r.t, r.broker.MintSubjectToken(r.t, ciphertest.ExchangeRolesAccount, role.pod))
	return role
}

// otherProjectRole is a role of an OtherProjectAccount pod: the session that entry fixes, of
// project Q, with a key of its own.
func (r *dispatchBrokerRig) otherProjectRole() *rigRole {
	r.t.Helper()
	role := r.newRole("other", ciphertest.OtherProjectSession, "rig-pod-other")
	role.writeSubject(r.t, r.broker.MintSubjectToken(r.t, ciphertest.OtherProjectAccount, role.pod))
	return role
}

// environment is a role's whole environment: exactly the DISPATCH_ and AGENT_SECRETS_ variables
// the launch golden names, with the rig's values, the two the plugin sets in a role's shell
// (DISPATCH_SESSION_ID, its session, and DISPATCH_HOST, packages/envoy-client/src/dispatch-cli.ts),
// and HOME and PATH. A golden variable the rig has no value for fails the test: the launch moved
// and the rig must move with it. With sharedTokenFile set it is the launch of a deployment
// without dispatch_token_broker instead, whose role reads the shared token through
// DISPATCH_TOKEN_FILE where DISPATCH_TOKEN_BROKER stands under the setting
// (internal/runtime/sandbox/manifest.go, brokerOwned).
func (r *dispatchBrokerRig) environment(role *rigRole, sharedTokenFile string) []string {
	r.t.Helper()
	values := map[string]string{
		"DISPATCH_URL":                   r.url,
		"DISPATCH_TOKEN_BROKER":          r.launch["DISPATCH_TOKEN_BROKER"],
		cipherclient.BrokerURLVar:        r.broker.URL,
		cipherclient.IdentityVar:         r.launch[cipherclient.IdentityVar],
		cipherclient.MachineTokenFileVar: role.subject,
		cipherclient.KeyDirVar:           role.keyDir,
	}
	env := []string{
		"DISPATCH_SESSION_ID=" + role.session, "DISPATCH_HOST=omp", "HOME=" + role.home, "PATH=" + os.Getenv("PATH"),
	}
	for name := range r.launch {
		value, ok := values[name]
		if !ok {
			r.t.Fatalf("the launch golden names %s, which the rig has no value for", name)
		}
		if name == "DISPATCH_TOKEN_BROKER" && sharedTokenFile != "" {
			name, value = "DISPATCH_TOKEN_FILE", sharedTokenFile
		}
		env = append(env, name+"="+value)
	}
	slices.Sort(env)
	return env
}

// dispatchNames is the name of every variable of env whose name holds DISPATCH, without a value.
func dispatchNames(env []string) []string {
	var names []string
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); strings.Contains(name, "DISPATCH") {
			names = append(names, name)
		}
	}
	return names
}

// rigRun is what one run of the dispatch command printed and its exit status.
type rigRun struct {
	stdout, stderr string
	code           int
}

// outcome is the run in one line: its exit status and the first line it printed.
func (run rigRun) outcome() string {
	printed := strings.TrimSpace(run.stdout + "\n" + run.stderr)
	line, _, _ := strings.Cut(printed, "\n")
	return fmt.Sprintf("exit %d: %s", run.code, line)
}

// command runs `bun packages/envoy-client/bin/dispatch.ts args...` in env, from the role's home,
// as an Oh My Pi session's shell runs `dispatch` (handoff_records_live_test.go's cliOut).
func (r *dispatchBrokerRig) command(role *rigRole, env []string, args ...string) rigRun {
	r.t.Helper()
	run := r.dispatchCommand(nil, role, env, args...)
	return r.ran(run, run.command.Run())
}

// commandIntrospecting runs the dispatch command as command does, under span, which the caller
// sizes to its run, and reads each broker token that a request from mark on carries back at the
// broker's introspection while the command runs, as soon as the request reaches the proxy. The
// broker names no session and no expiry of a token that has expired, and a run longer than a
// token's life outlives the tokens it presented first, so a reading after the run would find those
// expired. Introspect fails the test with t.Fatalf, which must run on the test's goroutine, so the
// reads run here: another goroutine waits for the command, and this one reads at each arrival the
// proxy signals and once more after the command exits.
func (r *dispatchBrokerRig) commandIntrospecting(mark int, span testwait.Span, role *rigRole, env []string, args ...string) rigRun {
	r.t.Helper()
	run := r.dispatchCommand([]testwait.Span{span}, role, env, args...)
	command := run.command
	if err := command.Start(); err != nil {
		return r.ran(run, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	done := false
	defer func() {
		if !done {
			_ = command.Process.Kill()
			testwait.Receive(r.t, "the dispatch command to exit after its kill", exited)
		}
	}()
	next := mark
	read := func() {
		var digests []string
		digests, next = r.proxy.tokensFrom(next)
		for _, digest := range digests {
			r.introspect(digest)
		}
	}
	for {
		select {
		case <-r.proxy.arrived:
			read()
		case err := <-exited:
			done = true
			read()
			return r.ran(run, err)
		}
	}
}

// dispatchRun is one run of `bun packages/envoy-client/bin/dispatch.ts args...`: the command, the
// context that bounds it (testwait.Context: its end kills the command, and a second after it the
// pipes a child of the command still holds are closed), and the buffers its standard output and
// standard error go to.
type dispatchRun struct {
	args           []string
	command        *exec.Cmd
	bound          context.Context
	stdout, stderr *bytes.Buffer
}

// dispatchCommand is the dispatch command with args in env, from the role's home, under
// testwait.Context of spans.
func (r *dispatchBrokerRig) dispatchCommand(spans []testwait.Span, role *rigRole, env []string, args ...string) dispatchRun {
	bound := testwait.Context(r.t, spans...)
	command := exec.CommandContext(bound, r.bun, append([]string{filepath.Join(r.root, "packages", "envoy-client", "bin", "dispatch.ts")}, args...)...)
	command.WaitDelay = time.Second
	command.Dir = role.home
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	return dispatchRun{args: args, command: command, bound: bound, stdout: &stdout, stderr: &stderr}
}

// ran is the dispatch run call, which ended with err. A run its bound ended, and an error other
// than the command's own exit status, fail the test.
func (r *dispatchBrokerRig) ran(call dispatchRun, err error) rigRun {
	r.t.Helper()
	run := rigRun{stdout: call.stdout.String(), stderr: call.stderr.String()}
	if call.bound.Err() != nil {
		r.t.Fatalf("dispatch %s under bun did not exit before testwait.Context ended (%v); it printed:\n%s\n%s",
			strings.Join(call.args, " "), err, run.stdout, run.stderr)
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			r.t.Fatalf("run dispatch %s under bun: %v", strings.Join(call.args, " "), err)
		}
		run.code = exit.ExitCode()
	}
	return run
}

// daemonSubject writes a subject token of a DaemonExchangeAccount pod, the daemon's own pod
// identity, to a file of its own and answers the file and the pod.
func (r *dispatchBrokerRig) daemonSubject() (string, string) {
	r.t.Helper()
	pod := "rig-daemon-pod-" + strings.ToLower(randomSuffix(r.t)[:6])
	return r.file("daemon-exchange-token-"+pod, r.broker.MintSubjectToken(r.t, ciphertest.DaemonExchangeAccount, pod)), pod
}

// daemonBoot is the configuration and the environment the daemon of project P boots with under
// dispatch_token_broker: Dispatch through the proxy, and its pod identity, the subject token in the
// file subject, traded at the rig's broker.
func (r *dispatchBrokerRig) daemonBoot(subject string) (config.Config, func(string) string) {
	return config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true}, getenvOf(map[string]string{
		cipherclient.BrokerURLVar: r.broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: subject,
	})
}

// daemonClient is the daemon's Dispatch client of project P as boot builds it under
// dispatch_token_broker (dispatchCredential, daemonDispatchClient): its pod identity, the subject
// token in the file subject, traded at the rig's broker, read back by Dispatch's whoami through
// the proxy and checked, and the transport that client presents its token through. Every write
// names the session that token proves, legion-daemon:P.
func (r *dispatchBrokerRig) daemonClient(subject string) (*dispatch.HTTPClient, http.RoundTripper) {
	r.t.Helper()
	cfg, getenv := r.daemonBoot(subject)
	transport, err := settledDispatch(r.t.Context(), cfg, getenv, quietLogger())
	if err != nil {
		r.t.Fatalf("the daemon's boot under dispatch_token_broker: %v", err)
	}
	return daemonDispatchClient(cfg, transport, "", quietLogger()), transport
}

// daemonTokenClient is the broker client the daemon of project P trades its Dispatch credential
// through, built as boot builds it (daemonBrokerClient, which settleCredentials calls) from the
// same boot as daemonClient's, for a caller that puts the token transport over a base of its own.
func (r *dispatchBrokerRig) daemonTokenClient(subject string) *cipherclient.Client {
	r.t.Helper()
	cfg, getenv := r.daemonBoot(subject)
	client, _, err := daemonBrokerClient(cfg, brokerReason(cfg), getenv, quietLogger())
	if err != nil {
		r.t.Fatalf("the daemon's broker client under dispatch_token_broker: %v", err)
	}
	return client
}

// sharedDaemonClient is the Dispatch client of project P that a daemon without
// dispatch_token_broker built (daemonDispatchClient) before readBoot refused such a boot: the
// bearer dispatch_token_file names, the shared agent token. Each write names the session of the
// issue's project's daemon. It is the control of a write the shared token makes.
func (r *dispatchBrokerRig) sharedDaemonClient(sharedTokenFile string) *dispatch.HTTPClient {
	r.t.Helper()
	cfg := config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenFile: sharedTokenFile}
	return daemonDispatchClient(cfg, dispatch.BearerTransport(r.dispatch.token, http.DefaultTransport), "", quietLogger())
}

// otherProjectBrokerClient is a broker client built from the pieces daemonBrokerClient builds the
// daemon's from (cipherclient's machine identity, key and client) over OtherProjectAccount's pod
// identity, whose entry fixes the session OtherProjectSession of project Q.
func (r *dispatchBrokerRig) otherProjectBrokerClient() *cipherclient.Client {
	r.t.Helper()
	role := r.newRole("other-project-daemon-client", ciphertest.OtherProjectSession, "rig-pod-other-daemon")
	role.writeSubject(r.t, r.broker.MintSubjectToken(r.t, ciphertest.OtherProjectAccount, role.pod))
	return r.brokerClientFor(role)
}

// brokerClientFor keeps one real identity/key/exchange path for fixture roles.
func (r *dispatchBrokerRig) brokerClientFor(role *rigRole) *cipherclient.Client {
	r.t.Helper()
	getenv := getenvOf(map[string]string{cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: role.subject})
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.broker.URL), Key: role.key, Subject: identity, Session: role.session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return client
}

// otherProjectDaemonClient is the daemon's client built from the same pieces (cipherclient's
// client and token transport, dispatch.New) over otherProjectBrokerClient: K4's control, a token
// of another project. Every write names that session (dispatch.WritesAs), the one its token
// proves.
func (r *dispatchBrokerRig) otherProjectDaemonClient() *dispatch.HTTPClient {
	r.t.Helper()
	return dispatch.New(r.url, api.DaemonAPIVersion(), cipherclient.NewTokenTransport(r.otherProjectBrokerClient(), http.DefaultTransport), dispatch.WritesAs(ciphertest.OtherProjectSession))
}

// rigClients is scripts/e2e/dispatch-broker-clients.ts running in a role's environment: the
// client the dispatch command builds and the client the pi-envoy plugin builds, in one process
// that lives as long as the test.
type rigClients struct {
	t      *testing.T
	stdin  io.WriteCloser
	lines  chan string
	stderr *syncBuffer
	next   int
}

// clientAnswer is the driver's answer to one write.
type clientAnswer struct {
	ID      string          `json:"id"`
	OK      bool            `json:"ok"`
	Answer  json.RawMessage `json:"answer"`
	Message string          `json:"message"`
	Status  *int            `json:"status"`
	Code    *string         `json:"code"`
}

// field is the string at path in the write's answer, "" where there is none.
func (a clientAnswer) field(path ...string) string {
	var value any
	if json.Unmarshal(a.Answer, &value) != nil {
		return ""
	}
	for _, name := range path {
		fields, ok := value.(map[string]any)
		if !ok {
			return ""
		}
		value = fields[name]
	}
	text, _ := value.(string)
	return text
}

// outcome is the answer in one line: ok, or the failed write's message.
func (a clientAnswer) outcome() string {
	if a.OK {
		return "ok"
	}
	status := "no answer from Dispatch"
	if a.Status != nil {
		status = strconv.Itoa(*a.Status)
	}
	return fmt.Sprintf("failed (%s): %s", status, a.Message)
}

// startClients starts the driver in env, from the role's home, and waits for it to say both
// clients' settings resolved.
func (r *dispatchBrokerRig) startClients(role *rigRole, env []string) *rigClients {
	t := r.t
	t.Helper()
	command := exec.Command(r.bun, filepath.Join(r.root, "scripts", "e2e", "dispatch-broker-clients.ts"))
	command.Dir = role.home
	command.Env = env
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &rigClients{t: t, stdin: stdin, lines: make(chan string, 16), stderr: &syncBuffer{}}
	command.Stderr = c.stderr
	if err := command.Start(); err != nil {
		t.Fatalf("start the clients' driver: %v", err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer close(c.lines)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 16<<20)
		for scanner.Scan() {
			c.lines <- scanner.Text()
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-read:
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			testwait.Receive(t, "the clients' driver's stdout reader to end after its kill", read)
		}
		testwait.Returns(t, "the clients' driver to exit", func() { _ = command.Wait() })
	})
	var ready struct {
		Ready   bool   `json:"ready"`
		Session string `json:"session"`
	}
	if line := c.read(2 * time.Minute); json.Unmarshal([]byte(line), &ready) != nil || !ready.Ready || ready.Session != role.session {
		t.Fatalf("the clients' driver started with %q, want it ready as %s\nits stderr:\n%s", line, role.session, c.stderr.String())
	}
	return c
}

// read is the driver's next line, failing the test when none comes within wait.
func (c *rigClients) read(wait time.Duration) string {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			c.t.Fatalf("the clients' driver ended\nits stderr:\n%s", c.stderr.String())
		}
		return line
	case <-time.After(wait):
		c.t.Fatalf("the clients' driver answered nothing in %s\nits stderr:\n%s", wait, c.stderr.String())
	}
	return ""
}

// write asks client ("cli" or "plugin") to make one write, its method called with args, and
// answers the driver's answer.
func (c *rigClients) write(client, method string, args ...any) clientAnswer {
	c.t.Helper()
	c.next++
	id := strconv.Itoa(c.next)
	if args == nil {
		args = []any{}
	}
	request, err := json.Marshal(map[string]any{"id": id, "client": client, "method": method, "args": args})
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.stdin.Write(append(request, '\n')); err != nil {
		c.t.Fatalf("ask the clients' driver: %v\nits stderr:\n%s", err, c.stderr.String())
	}
	line := c.read(3 * time.Minute)
	var answer clientAnswer
	if err := json.Unmarshal([]byte(line), &answer); err != nil || answer.ID != id {
		c.t.Fatalf("the clients' driver answered %q to request %s (%v)", line, id, err)
	}
	return answer
}

// proxyRecord is one request through the proxy: when it came, at which of the proxy's two
// addresses, its method and route, its Authorization scheme, the digest of the token it presented,
// and the status and code Dispatch answered.
type proxyRecord struct {
	At      time.Time
	Address string
	Method  string
	Route   string
	Scheme  string
	Token   string
	Status  int
	Code    string
}

// recordingProxy is the proxy in front of Dispatch: it forwards each request as it came and keeps
// a record of it. The tokens themselves are kept apart, by digest, for the broker's
// introspection alone; no table prints one.
//
// A request's record takes its place when the request arrives, and its status and code only once
// the handler is done with Dispatch's answer, gone out whole or broken off, which can be after the
// client has read that answer and returned: the client stops reading at the body's last byte, while
// the handler is still writing.
// So a reader that marks the records, has a client write and then reads them (since) waits for
// every request it may have read in flight to land, rather than reading before its record does.
type recordingProxy struct {
	mu      sync.Mutex
	landed  *sync.Cond // signalled each time a request's record lands
	target  *url.URL
	records []proxyRecord
	// inFlight is the index in records of each request whose handler has not finished.
	inFlight map[int]struct{}
	tokens   map[string]string
	// preserveHost retains the dev-sign-in fence's public Host in browser proofs.
	// It is set before requests and is false in the existing broker proofs.
	preserveHost bool
	// arrived signals that a request's record has taken its place in records, its token's digest
	// already set. The handler sends without blocking, and the channel holds one signal, so
	// signals that come while one is unread fold into it: a reader reads every record from its
	// own index on (tokensFrom), whatever number of signals it took.
	arrived chan struct{}
}

// newRecordingProxy is a proxy with no record, pointed at no Dispatch yet (forward).
func newRecordingProxy() *recordingProxy {
	p := &recordingProxy{inFlight: map[int]struct{}{}, tokens: map[string]string{}, arrived: make(chan struct{}, 1)}
	p.landed = sync.NewCond(&p.mu)
	return p
}

// forward points the proxy at Dispatch.
func (p *recordingProxy) forward(base string) {
	target, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	p.target = target
	p.mu.Unlock()
}

// at is the proxy's handler at the address it names.
func (p *recordingProxy) at(address string) http.Handler {
	forward := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			p.mu.Lock()
			target := p.target
			p.mu.Unlock()
			out.SetURL(target)
			if p.preserveHost {
				out.Out.Host = out.In.Host
			}
		},
		FlushInterval: -1,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		record := proxyRecord{At: time.Now(), Address: address, Method: request.Method, Route: request.URL.RequestURI()}
		record.Scheme, record.Token = p.credential(request.Header.Get("Authorization"))
		p.mu.Lock()
		ready := p.target != nil
		index := len(p.records)
		p.records = append(p.records, record)
		p.inFlight[index] = struct{}{}
		p.mu.Unlock()
		select {
		case p.arrived <- struct{}{}:
		default:
		}
		answer := &answerRecorder{ResponseWriter: w}
		// The record lands on every way out of this handler. ReverseProxy, under an HTTP server,
		// aborts the handler with panic(http.ErrAbortHandler) when an answer breaks off part way,
		// so a landing after ServeHTTP would never run and every landedSince() from its mark would
		// wait for good. The deferred landing records what the proxy saw, and the panic goes on to the
		// server as before.
		defer func() {
			record.Status = answer.status
			if record.Status == 0 {
				record.Status = http.StatusOK
			}
			if record.Status/100 != 2 {
				var refusal struct {
					Code string `json:"code"`
				}
				if json.Unmarshal(answer.body.Bytes(), &refusal) == nil {
					record.Code = refusal.Code
				}
			}
			p.mu.Lock()
			p.records[index] = record
			delete(p.inFlight, index)
			p.landed.Broadcast()
			p.mu.Unlock()
		}()
		if ready {
			forward.ServeHTTP(answer, request)
		} else {
			http.Error(answer, "the rig's proxy has no Dispatch yet", http.StatusServiceUnavailable)
		}
	})
}

// credential is the scheme of an Authorization header and the digest of its token, keeping the
// token for introspection: "none" and no digest where the request carried no header.
func (p *recordingProxy) credential(header string) (string, string) {
	if header == "" {
		return "none", ""
	}
	scheme, token, _ := strings.Cut(header, " ")
	sum := sha256.Sum256([]byte(token))
	digest := hex.EncodeToString(sum[:])[:12]
	p.mu.Lock()
	p.tokens[digest] = token
	p.mu.Unlock()
	return scheme, digest
}

// token is the token whose digest is digest.
func (p *recordingProxy) token(digest string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tokens[digest]
}

// count is how many requests have reached the proxy, those still in flight included.
func (p *recordingProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.records)
}

// tokensFrom is the digest of the token of each DPoP request recorded at index or after it, and
// how many requests are recorded, the index to read from next.
func (p *recordingProxy) tokensFrom(index int) ([]string, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var digests []string
	for _, record := range p.records[index:] {
		if record.Scheme == "DPoP" {
			digests = append(digests, record.Token)
		}
	}
	return digests, len(p.records)
}

// since is every request recorded after the first mark, once each of them has landed
// (landedSince), waited for within testwait's span on t's goroutine. A caller reads it after the
// writes it made returned, so each request of those writes has reached the proxy and taken its
// place; only its answer can still be going out, and that ends.
func (p *recordingProxy) since(t *testing.T, mark int) []proxyRecord {
	t.Helper()
	var records []proxyRecord
	testwait.Returns(t, fmt.Sprintf("every request the proxy recorded from %d on to land", mark), func() { records = p.landedSince(mark) })
	return records
}

// landedSince is every request recorded after the first mark, once each of them has landed, with
// no bound of its own.
func (p *recordingProxy) landedSince(mark int) []proxyRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.inFlightFrom(mark) {
		p.landed.Wait()
	}
	return append([]proxyRecord(nil), p.records[mark:]...)
}

// inFlightFrom is whether a request recorded at mark or after it is still in flight. The caller
// holds p.mu.
func (p *recordingProxy) inFlightFrom(mark int) bool {
	for index := range p.inFlight {
		if index >= mark {
			return true
		}
	}
	return false
}

// answerRecorder is a ResponseWriter that keeps the status written and the first bytes of the
// body, where a refusal's code is.
type answerRecorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (a *answerRecorder) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *answerRecorder) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if room := 8<<10 - a.body.Len(); room > 0 {
		a.body.Write(b[:min(len(b), room)])
	}
	return a.ResponseWriter.Write(b)
}

func (a *answerRecorder) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// rigWrite is one write a test asked of a client, or one read of the daemon's, with the requests
// the proxy recorded while it ran and how the client ended it.
type rigWrite struct {
	write   string
	client  string
	read    bool
	at      time.Duration
	ok      bool
	outcome string
	err     error
	records []proxyRecord
}

// mutations is every request of the write but a GET: the write itself, past the reads a client
// makes on its way.
func (w rigWrite) mutations() []proxyRecord {
	var written []proxyRecord
	for _, record := range w.records {
		if record.Method != http.MethodGet {
			written = append(written, record)
		}
	}
	return written
}

// daemonCall runs one method of the daemon's client and answers it as a rigWrite.
func (r *dispatchBrokerRig) daemonCall(name string, read bool, do func() error) rigWrite {
	r.t.Helper()
	var err error
	records := r.during(func() { err = do() })
	outcome := "ok"
	if err != nil {
		outcome = "failed: " + err.Error()
	}
	return rigWrite{write: name, client: "the daemon's client", read: read, ok: err == nil, outcome: outcome, err: err, records: records}
}

// refusal is the status and code of Dispatch's refusal err carries, 0 and "" for none.
func refusal(err error) (int, string) {
	var refused *dispatch.Error
	if errors.As(err, &refused) {
		return refused.Status, refused.Code
	}
	return 0, ""
}

// rigReport is a test's result, written to TMPDIR as Markdown.
type rigReport struct {
	r    *dispatchBrokerRig
	text strings.Builder
}

func (r *dispatchBrokerRig) report(title string) *rigReport {
	report := &rigReport{r: r}
	fmt.Fprintf(&report.text, "# %s\n\n", title)
	return report
}

// say adds a paragraph.
func (p *rigReport) say(format string, args ...any) {
	fmt.Fprintf(&p.text, format+"\n\n", args...)
}

// quote adds text as written, in a fenced block.
func (p *rigReport) quote(text string) {
	fmt.Fprintf(&p.text, "```\n%s\n```\n\n", strings.TrimRight(text, "\n"))
}

// table adds a table under heading: its columns, then one row for each of rows, each cell
// escaped as writes escapes one.
func (p *rigReport) table(heading string, columns []string, rows [][]string) {
	fmt.Fprintf(&p.text, "## %s\n\n| %s |\n|%s\n", heading, strings.Join(columns, " | "), strings.Repeat(" --- |", len(columns)))
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = strings.ReplaceAll(strings.ReplaceAll(cell, "|", `\|`), "\n", " ")
		}
		fmt.Fprintf(&p.text, "| %s |\n", strings.Join(cells, " | "))
	}
	p.text.WriteString("\n")
}

// writes adds a table of writes under heading: one row for each request, beside the write that
// made it; a write that sent nothing is one row naming no route. start, when it is not the zero
// time, adds the column of each write's time since it.
func (p *rigReport) writes(heading string, writes []rigWrite, start time.Time) {
	fmt.Fprintf(&p.text, "## %s\n\n", heading)
	columns := []string{"write", "client", "outcome", "address", "route", "Authorization", "token", "status", "code", "names", "token expiry"}
	if !start.IsZero() {
		columns = append([]string{"at"}, columns...)
	}
	fmt.Fprintf(&p.text, "| %s |\n|%s\n", strings.Join(columns, " | "), strings.Repeat(" --- |", len(columns)))
	for _, write := range writes {
		label := write.write
		if write.read {
			label += " (read)"
		}
		records := write.records
		if len(records) == 0 {
			records = []proxyRecord{{Route: "(no request)"}}
		}
		for i, record := range records {
			row := []string{label, write.client, write.outcome}
			if i > 0 {
				row = []string{"", "", ""}
			}
			status, expiry := "", ""
			if record.Status != 0 {
				status = strconv.Itoa(record.Status)
			}
			if record.Scheme == "DPoP" {
				token := p.r.tokens[record.Token]
				expiry = fmt.Sprintf("%s (session %s, projects %s, active when read %t)",
					token.expiry().UTC().Format(time.RFC3339), token.Session, strings.Join(token.Projects, " "), token.Active)
			}
			names := ""
			if record.Route != "(no request)" {
				names = p.r.names(record)
			}
			row = append(row, record.Address, strings.TrimSpace(record.Method+" "+record.Route), record.Scheme, record.Token, status, record.Code, names, expiry)
			if !start.IsZero() {
				at := ""
				if i == 0 {
					at = fmt.Sprintf("%.0f s", write.at.Seconds())
				}
				row = append([]string{at}, row...)
			}
			for j, cell := range row {
				row[j] = strings.ReplaceAll(strings.ReplaceAll(cell, "|", `\|`), "\n", " ")
			}
			fmt.Fprintf(&p.text, "| %s |\n", strings.Join(row, " | "))
		}
	}
	p.text.WriteString("\n")
}

// write puts the report in a fresh directory under TMPDIR (os.MkdirTemp with no base) under name,
// and logs its path. The directory outlives the test, since the person reads the table after the
// run.
func (p *rigReport) write(name string) string {
	p.r.t.Helper()
	dir, err := os.MkdirTemp("", "dispatch-broker-"+name+"-")
	if err != nil {
		p.r.t.Fatalf("make a directory for the %s table: %v", name, err)
	}
	path := filepath.Join(dir, fmt.Sprintf("dispatch-broker-%s-%s.md", name, time.Now().UTC().Format("20060102T150405Z")))
	if err := os.WriteFile(path, []byte(p.text.String()), 0o644); err != nil {
		p.r.t.Fatalf("write the %s table: %v", name, err)
	}
	p.r.t.Logf("the %s table: %s", name, path)
	return path
}

// names says what a request addresses: an issue, a project or a document of P or Q, a message or a
// comment by its id alone, whose issue its route does not name, or something that belongs to no
// issue — a session's own conversation, the caller itself. A route of each version of the API
// names its object the same way: PutRoleHolders writes
// /api/v2/issues/{key}/role-holder-session-set, an issue's route as much as /api/v1/issues/{key}.
func (r *dispatchBrokerRig) names(record proxyRecord) string {
	route, _, _ := strings.Cut(record.Route, "?")
	if versioned, ok := strings.CutPrefix(route, "/api/v"); ok {
		_, route, _ = strings.Cut(versioned, "/")
	}
	parts := strings.Split(route, "/")
	switch {
	case len(parts) >= 2 && parts[0] == "issues":
		project, _, _ := strings.Cut(parts[1], "-")
		return "issue " + parts[1] + " of " + project
	case len(parts) >= 2 && parts[0] == "projects":
		return "project " + parts[1]
	case len(parts) >= 2 && parts[0] == "artifacts":
		if r.documentsOfP[parts[1]] {
			return "a document of " + rigP
		}
		return "a document outside " + rigP
	case len(parts) >= 2 && parts[0] == "agents":
		return "no issue: session " + parts[1] + "'s own conversation"
	case len(parts) >= 2 && parts[0] == "messages":
		return "a message: the route names no issue"
	case len(parts) >= 2 && parts[0] == "comments":
		return "a comment: the route names no issue"
	case len(parts) >= 2 && parts[0] == "handoffs":
		return "a handoff record"
	case len(parts) >= 2 && parts[0] == "asks":
		return "an ask"
	}
	return "no issue"
}

// namesP is whether a request addresses an issue, a project or a document of P.
func (r *dispatchBrokerRig) namesP(record proxyRecord) bool {
	names := r.names(record)
	return strings.HasSuffix(names, " of "+rigP) || names == "project "+rigP
}

// eventHeader is the sequence and the type of one event of an issue's event log.
type eventHeader struct {
	Seq  int64  `json:"seq"`
	Type string `json:"type"`
}

// eventAt is the event of an issue's event log (dispatch.HTTPClient.EventsAfter) at sequence seq,
// nil where the log holds none.
func eventAt(events []json.RawMessage, seq int64) json.RawMessage {
	for _, event := range events {
		var header eventHeader
		if json.Unmarshal(event, &header) == nil && header.Seq == seq {
			return event
		}
	}
	return nil
}

// decodedFact says in words what intake.DecodeDispatchEvent made of an event.
func decodedFact(fact intake.Fact, err error) string {
	issue, isIssue := fact.(intake.DispatchIssue)
	switch {
	case err != nil:
		return "an error: " + err.Error()
	case fact == nil:
		return "no fact"
	case isIssue:
		return fmt.Sprintf("a DispatchIssue with DaemonActor %t and ActorSession %q", issue.DaemonActor, issue.ActorSession)
	}
	return fmt.Sprintf("a %T", fact)
}

// TestTheDaemonWritesAsItselfOnlyInItsProject is K2. "Only in its project" is the name of #4392's
// check, whose rule held a token that names a project to the writes of that project; it is no
// longer the rule (dispatch://INFRA-4799's R8), and the name stays because C3's run names it.
// Under dispatch_token_broker the daemon's own client, with the identity of P's daemon account,
// posts an issue message (PostMessage, its one conversation write) on an issue of P and on an issue
// of Q; on that issue of Q it also sets a status and writes a step record, its rating, a plan and
// the role holders, the writes of a daemon that runs a claim on another project's issue (legion
// claims spawn); it sets a status on its own issue of P; and the daemon's intake decodes the status
// events of both issues as the boot catch-up decodes Dispatch's event log
// (intake.DecodeDispatchEvent over EventsAfter). `dispatch whoami` runs in a role's environment of
// P. The result names each request's Authorization scheme and each answer's status, the decodes,
// whoami's output, and the names of the role's variables that hold DISPATCH.
//
// Controls: every write on P and on Q is accepted, each checked on its own so that a run shows
// the answer to every one; a write of the same client whose proof names an origin outside
// DISPATCH_PROOF_ORIGINS is refused 401 BROKER_TOKEN_PROOF_INVALID, so an accepted write is the
// token's and not a proof check left open; the status event on P's issue decodes as the daemon's
// own write, and each event of Q's issue as no fact, since the intake reads no other project's
// events; whoami names the project the role's token names; and with the setting off the same two
// messages carry Bearer and are both accepted, and whoami says it runs under the shared token.
func TestTheDaemonWritesAsItselfOnlyInItsProject(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := context.Background()
	report := r.report("K2: the daemon writes as itself, on an issue of its project and on an issue of another")

	subject, _ := r.daemonSubject()
	var client *dispatch.HTTPClient
	var transport http.RoundTripper
	boot := rigWrite{write: "boot: the trade and the whoami check of the daemon's own token", client: "the daemon's client", ok: true, outcome: "ok"}
	boot.records = r.during(func() { client, transport = r.daemonClient(subject) })
	onP := r.daemonCall("PostMessage on "+r.pIssue, false, func() error {
		return client.PostMessage(ctx, r.pIssue, "The daemon's notice on an issue of its own project.", "")
	})
	onQ := r.daemonCall("PostMessage on "+r.qIssue, false, func() error {
		return client.PostMessage(ctx, r.qIssue, "The daemon's notice on an issue of another project.", "")
	})
	// The other writes of a daemon that runs a claim on the issue of Q: its status, at the sequence
	// of its read of the issue, and its records with the values daemonScript writes.
	var shownQ, writtenOnQ dispatch.Issue
	readOfQ := r.daemonCall("IssueRow on "+r.qIssue, true, func() error {
		var err error
		shownQ, err = client.IssueRow(ctx, r.qIssue)
		return err
	})
	statusOnQ := r.daemonCall("SetStatusAt on "+r.qIssue, false, func() error {
		var err error
		writtenOnQ, err = client.SetStatusAt(ctx, shownQ, "in_progress")
		return err
	})
	stepID, step := uuid.NewString(), daemonStep(r.qIssue, time.Now().UTC())
	stepOnQ := r.daemonCall("PutStep on "+r.qIssue, false, func() error {
		return client.PutStep(ctx, r.qIssue, stepID, step)
	})
	ratingOnQ := r.daemonCall("PutStepRating on "+r.qIssue, false, func() error {
		return client.PutStepRating(ctx, r.qIssue, stepID, step, daemonRating)
	})
	planOnQ := r.daemonCall("PutPlan on "+r.qIssue, false, func() error {
		return client.PutPlan(ctx, r.qIssue, uuid.NewString(), daemonPlan())
	})
	holdersOnQ := r.daemonCall("PutRoleHolders on "+r.qIssue, false, func() error {
		return client.PutRoleHolders(ctx, r.qIssue, []dispatch.RoleHolder{})
	})
	// A status on the daemon's own issue of P, at the sequence of its read of the issue, and the
	// event logs of both issues, which the daemon's intake decodes below.
	var shownP, writtenOnP dispatch.Issue
	readOfP := r.daemonCall("IssueRow on "+r.pDaemon, true, func() error {
		var err error
		shownP, err = client.IssueRow(ctx, r.pDaemon)
		return err
	})
	statusOnP := r.daemonCall("SetStatusAt on "+r.pDaemon, false, func() error {
		var err error
		writtenOnP, err = client.SetStatusAt(ctx, shownP, "in_progress")
		return err
	})
	var eventsOfP, eventsOfQ []json.RawMessage
	readP := r.daemonCall("EventsAfter on "+r.pDaemon, true, func() error {
		var err error
		eventsOfP, err = client.EventsAfter(ctx, r.pDaemon, 0)
		return err
	})
	readQ := r.daemonCall("EventsAfter on "+r.qIssue, true, func() error {
		var err error
		eventsOfQ, err = client.EventsAfter(ctx, r.qIssue, 0)
		return err
	})
	outside := r.daemonCall("PostMessage on "+r.pIssue+", sent to an origin DISPATCH_PROOF_ORIGINS does not name", false, func() error {
		return dispatch.New(r.outside, api.DaemonAPIVersion(), transport, dispatch.WritesAs(dispatch.DaemonSession(rigP))).PostMessage(ctx, r.pIssue, "The daemon's notice at an address Dispatch was not told of.", "")
	})
	role := r.registeredRole("k2")
	on := r.environment(role, "")
	whoamiOn := r.command(role, on, "whoami")

	shared := r.file("dispatch-shared-token", r.dispatch.token)
	bearer := r.sharedDaemonClient(shared)
	offP := r.daemonCall("PostMessage on "+r.pIssue, false, func() error {
		return bearer.PostMessage(ctx, r.pIssue, "The daemon's notice under the shared token, on an issue of its project.", "")
	})
	offQ := r.daemonCall("PostMessage on "+r.qIssue, false, func() error {
		return bearer.PostMessage(ctx, r.qIssue, "The daemon's notice under the shared token, on an issue of another project.", "")
	})
	off := r.environment(role, shared)
	whoamiOff := r.command(role, off, "whoami")

	// The daemon's intake decodes each event as the boot catch-up decodes Dispatch's event log: the
	// status event its write on its own issue of P made, and each event of the issue of Q, the
	// status event of its write there among them.
	eventOfP := eventAt(eventsOfP, writtenOnP.LastSeq)
	factOfP, _, errOfP := intake.DecodeDispatchEvent(rigP, r.pDaemon, eventOfP)
	var decodesOfQ, factsOfQ []string
	for _, event := range eventsOfQ {
		var header eventHeader
		_ = json.Unmarshal(event, &header)
		fact, _, err := intake.DecodeDispatchEvent(rigP, r.qIssue, event)
		decode := fmt.Sprintf("sequence %d, %s: %s", header.Seq, header.Type, decodedFact(fact, err))
		decodesOfQ = append(decodesOfQ, decode)
		if fact != nil || err != nil {
			factsOfQ = append(factsOfQ, decode)
		}
	}

	report.say("The daemon's client of project %s, with dispatch_token_broker on: its pod identity is the rig's DaemonExchangeAccount, traded at the broker %s; Dispatch is reached through the proxy %s, which DISPATCH_PROOF_ORIGINS names, and %s, which it does not.", rigP, r.broker.URL, r.url, r.outside)
	report.writes("The setting on", []rigWrite{boot, onP, onQ, readOfQ, statusOnQ, stepOnQ, ratingOnQ, planOnQ, holdersOnQ, readOfP, statusOnP, readP, readQ, outside}, time.Time{})
	report.say("The daemon's intake, for project %s, decodes the status event at sequence %d of %s, the daemon's own issue, as %s.", rigP, writtenOnP.LastSeq, r.pDaemon, decodedFact(factOfP, errOfP))
	report.say("It decodes each event of %s, an issue of %s, the status event of the daemon's write at sequence %d among them: %s.", r.qIssue, rigQ, writtenOnQ.LastSeq, strings.Join(decodesOfQ, "; "))
	report.say("`dispatch whoami` in the environment of the role %s, a registered session of an ExchangeRolesAccount pod of %s (%s):", role.session, rigP, whoamiOn.outcome())
	report.quote(whoamiOn.stdout + whoamiOn.stderr)
	report.say("The variables of that environment whose name holds DISPATCH: %s.", strings.Join(dispatchNames(on), ", "))
	report.writes("The setting off: the shared token from dispatch_token_file", []rigWrite{offP, offQ}, time.Time{})
	report.say("`dispatch whoami` in the same role's environment with the setting off (%s):", whoamiOff.outcome())
	report.quote(whoamiOff.stdout + whoamiOff.stderr)
	report.say("The variables of that environment whose name holds DISPATCH: %s.", strings.Join(dispatchNames(off), ", "))
	report.write("k2")

	// Each write on Q, and the status on P, is checked on its own, so that one refused write
	// leaves the answers to the others in the run's log.
	for _, write := range []rigWrite{onQ, statusOnQ, stepOnQ, ratingOnQ, planOnQ, holdersOnQ, statusOnP} {
		if write.err != nil || len(write.records) != 1 || write.records[0].Scheme != "DPoP" || write.records[0].Status/100 != 2 {
			t.Errorf("under the setting the daemon's %s = %s; the proxy recorded %+v; want one request under DPoP, answered 2xx", write.write, write.outcome, write.records)
		}
	}
	for _, read := range []rigWrite{readOfQ, readOfP} {
		if read.err != nil {
			t.Errorf("under the setting the daemon's %s = %s, want the issue its status write is fenced on", read.write, read.outcome)
		}
	}
	for _, read := range []rigWrite{readP, readQ} {
		if read.err != nil {
			t.Errorf("under the setting the daemon's %s = %s, want the issue's event log", read.write, read.outcome)
		}
	}
	issueOfP, isIssue := factOfP.(intake.DispatchIssue)
	switch {
	case eventOfP == nil:
		t.Errorf("the event log of %s holds no event at sequence %d, the sequence the daemon's status write answered (%s)", r.pDaemon, writtenOnP.LastSeq, statusOnP.outcome)
	case errOfP != nil || !isIssue || !issueOfP.DaemonActor || issueOfP.ActorSession != "":
		t.Errorf("the daemon's intake decodes its status event on %s, its own issue, as %s; want a DispatchIssue with DaemonActor true and no ActorSession", r.pDaemon, decodedFact(factOfP, errOfP))
	}
	if len(eventsOfQ) == 0 {
		t.Errorf("the event log of %s holds no event, want at least the issue's creation", r.qIssue)
	}
	if writtenOnQ.LastSeq != 0 && eventAt(eventsOfQ, writtenOnQ.LastSeq) == nil {
		t.Errorf("the event log of %s holds no event at sequence %d, the sequence the daemon's status write answered", r.qIssue, writtenOnQ.LastSeq)
	}
	for _, decode := range factsOfQ {
		t.Errorf("the daemon's intake decodes an event of %s, an issue of %s, as more than no fact (%s); want no fact, since it reads no other project's events", r.qIssue, rigQ, decode)
	}

	only := func(write rigWrite) proxyRecord {
		t.Helper()
		if len(write.records) != 1 {
			t.Fatalf("%s: the proxy recorded %d requests, want 1: %+v", write.write, len(write.records), write.records)
		}
		return write.records[0]
	}
	if record := only(onP); onP.err != nil || record.Scheme != "DPoP" || record.Status != http.StatusCreated {
		t.Errorf("under the setting the daemon's write to its own project %s went %s and was answered %d %s (%v), want DPoP and 201", r.pIssue, record.Scheme, record.Status, record.Code, onP.err)
	}
	if status, code := refusal(outside.err); only(outside).Address != "outside" || status != http.StatusUnauthorized || code != "BROKER_TOKEN_PROOF_INVALID" {
		t.Errorf("a write whose proof names %s, an origin DISPATCH_PROOF_ORIGINS does not name, was answered %d %s (%v), want 401 BROKER_TOKEN_PROOF_INVALID", r.outside, status, code, outside.err)
	}
	for _, write := range []rigWrite{offP, offQ} {
		if record := only(write); write.err != nil || record.Scheme != "Bearer" || record.Status != http.StatusCreated {
			t.Errorf("without the setting %s went %s and was answered %d %s (%v), want Bearer and 201", write.write, record.Scheme, record.Status, record.Code, write.err)
		}
	}
	if whoamiOn.code != 0 || !strings.Contains(whoamiOn.stdout, "acts for "+r.broker.Operator) || !strings.Contains(whoamiOn.stdout, " Its token names project "+rigP+".") {
		t.Errorf("dispatch whoami in the role's environment under the setting = %s, want it acting for %s and naming the project %s its token names", whoamiOn.outcome(), r.broker.Operator, rigP)
	}
	for _, name := range dispatchNames(on) {
		if name == "DISPATCH_TOKEN" || name == "DISPATCH_TOKEN_FILE" {
			t.Errorf("the role's environment under the setting names %s: a role gets no Dispatch token at its start", name)
		}
	}
	if whoamiOff.code != 0 || !strings.Contains(whoamiOff.stdout, "runs under the shared token") {
		t.Errorf("dispatch whoami in the role's environment without the setting = %s, want it running under the shared token", whoamiOff.outcome())
	}
}

// k3Lifetime is how long an access token of K3's broker lives.
const k3Lifetime = 420 * time.Second

// k3Writes are the times after its start each client of K3 writes at: twice before the first
// token's renewal, which every client trades at half the token's life, 210 s after it lands
// (cipherclient's renewalAt, and renewalAt of packages/cipher-client/src/token-client.ts), once
// past that renewal and before the first token's expiry, and once past that expiry.
var k3Writes = []time.Duration{0, 60 * time.Second, 300 * time.Second, 450 * time.Second}

// TestEveryClientRenewsAndStopsOnARefusal is K3: with the broker's access tokens living 420 s,
// three long-lived clients - the dispatch command's client and the pi-envoy plugin's, held in
// scripts/e2e/dispatch-broker-clients.ts, each writing a comment, and the daemon's, writing an
// issue message - each write at their start, after 60 s, after 300 s and after 450 s; the result
// holds each write's time, status and the expiry of the token it carried. Then each subject token
// file is rewritten with a token for an account the rig does not list, so the exchange is refused
// for good; each client tries one more write once the token it holds has expired, and the
// `dispatch` command runs one write in a process of its own; the result holds each client's
// message, that command's exit status and the proxy's record from the refusal on.
//
// Controls: for each client the writes at the start and at 60 s carry the same token, so a client
// that trades for every write fails; its writes carry at least two tokens, and its write at 450 s
// comes after the expiry of the token its first carried, so renewal is told from one trade per
// write; after the refusal each message names the broker's refusal, the command's exit status is
// not 0, and the proxy records no request at all from the refusal on.
//
// It takes about fifteen minutes, so it runs only when LEGION_E2E_TOKEN_RENEWAL=1.
//
//nolint:paralleltest // its clients write at fixed moments of a 420 s token's life (k3Writes after its start, k3Lifetime), steps the wall clock orders, which the load of a rig beside it could push past a renewal.
func TestEveryClientRenewsAndStopsOnARefusal(t *testing.T) {
	if os.Getenv("LEGION_E2E_TOKEN_RENEWAL") != "1" {
		t.Skip("LEGION_E2E_TOKEN_RENEWAL is not 1: this check waits out three token lifetimes, about fifteen minutes, so it runs only when that variable asks for it")
	}
	r := newDispatchBrokerRig(t, k3Lifetime)
	ctx := context.Background()
	role := r.registeredRole("k3")
	env := r.environment(role, "")
	clients := r.startClients(role, env)
	subject, daemonPod := r.daemonSubject()
	daemonClient, _ := r.daemonClient(subject)

	type client struct {
		name  string
		write func() (bool, string, error)
	}
	comment := func(via string) func() (bool, string, error) {
		return func() (bool, string, error) {
			answer := clients.write(via, "comment", r.pIssue, map[string]any{
				"body":  "A comment of the " + via + " client, made as long after its start as the rig asked.",
				"actor": map[string]string{"kind": "session", "id": role.session},
			})
			return answer.OK, answer.outcome(), nil
		}
	}
	three := []client{
		{"the dispatch command's client", comment("cli")},
		{"the pi-envoy plugin's client", comment("plugin")},
		{"the daemon's client", func() (bool, string, error) {
			err := daemonClient.PostMessage(ctx, r.pIssue, "An issue message of the daemon's, made as long after its start as the rig asked.", "")
			if err != nil {
				return false, "failed: " + err.Error(), err
			}
			return true, "ok", nil
		}},
	}
	start := time.Now()
	written := map[string][]rigWrite{}
	var timed []rigWrite
	for _, after := range k3Writes {
		time.Sleep(time.Until(start.Add(after)))
		for _, c := range three {
			write := rigWrite{write: fmt.Sprintf("write after %.0f s", after.Seconds()), client: c.name, at: time.Since(start)}
			write.records = r.during(func() { write.ok, write.outcome, write.err = c.write() })
			written[c.name] = append(written[c.name], write)
			timed = append(timed, write)
		}
	}

	// The refusal: each subject token file now holds a token of an account the rig's exchange does
	// not list, and each client writes once the token it holds has expired. The proxy's record is
	// read from the rewrite on.
	mark := r.proxy.count()
	rewritten := time.Now()
	role.writeSubject(t, r.broker.MintSubjectToken(t, rigUnlistedAccount, role.pod))
	if err := os.WriteFile(subject, []byte(r.broker.MintSubjectToken(t, rigUnlistedAccount, daemonPod)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var held time.Time
	for _, writes := range written {
		last := writes[len(writes)-1]
		for _, record := range last.records {
			if expiry := r.tokens[record.Token].expiry(); expiry.After(held) {
				held = expiry
			}
		}
	}
	time.Sleep(time.Until(held.Add(5 * time.Second)))
	refusedFrom := time.Now()
	var refused []rigWrite
	for _, c := range three {
		write := rigWrite{write: "write once the token held has expired", client: c.name, at: time.Since(start)}
		write.ok, write.outcome, write.err = c.write()
		refused = append(refused, write)
	}
	command := r.command(role, env, "comment", "--issue", r.pIssue, "--body", "A comment of the dispatch command's own process, after the refusal.")
	refused = append(refused, rigWrite{write: "dispatch comment, a process of its own", client: "the dispatch command", at: time.Since(start), ok: command.code == 0, outcome: command.outcome()})
	after := r.proxy.since(t, mark)

	report := r.report("K3: every client renews its token, and a refused renewal stops its writes")
	var offsets []string
	for _, after := range k3Writes[1:] {
		offsets = append(offsets, fmt.Sprintf("%.0f s", after.Seconds()))
	}
	report.say("The broker's access tokens live %.0f s. The clients started at %s; each wrote at its start and after %s.", k3Lifetime.Seconds(), start.UTC().Format(time.RFC3339), strings.Join(offsets, ", "))
	report.writes("The timed writes", timed, start)
	report.say("At %s each subject token file was rewritten with a token of %s, which the rig's exchange does not list; the writes below came at %s, once the latest token held had expired (%s).",
		rewritten.UTC().Format(time.RFC3339), rigUnlistedAccount, refusedFrom.UTC().Format(time.RFC3339), held.UTC().Format(time.RFC3339))
	report.writes("The writes after the refusal", refused, start)
	report.say("The dispatch command's own process printed (%s):", command.outcome())
	report.quote(command.stdout + command.stderr)
	report.say("The proxy recorded %d requests from the rewrite on.", len(after))
	if len(after) > 0 {
		report.writes("The proxy's record from the rewrite on", []rigWrite{{write: "any", client: "any", records: after}}, start)
	}
	report.write("k3")

	for _, c := range three {
		writes := written[c.name]
		token := func(write rigWrite) string {
			if len(write.records) != 1 || write.records[0].Status/100 != 2 {
				t.Errorf("%s's %s = %s, the proxy recorded %+v; want one request, answered 2xx", c.name, write.write, write.outcome, write.records)
				return ""
			}
			return write.records[0].Token
		}
		tokens := make([]string, len(writes))
		for i, write := range writes {
			tokens[i] = token(write)
		}
		if tokens[0] == "" || tokens[0] != tokens[1] {
			t.Errorf("%s carried %q at its start and %q after 60 s, want the same token: a client that trades for every write fails here", c.name, tokens[0], tokens[1])
		}
		if distinct := slices.Compact(slices.Sorted(slices.Values(tokens))); len(distinct) < 2 {
			t.Errorf("%s carried one token throughout (%v), want it renewed", c.name, tokens)
		}
		if first := r.tokens[tokens[0]].expiry(); first.IsZero() || !start.Add(writes[3].at).After(first) {
			t.Errorf("%s's write after 450 s came at %s, want it after the expiry of the token its first write carried, %s", c.name, start.Add(writes[3].at).UTC().Format(time.RFC3339), first.UTC().Format(time.RFC3339))
		}
	}
	for _, write := range refused {
		if write.ok {
			t.Errorf("%s's %s succeeded (%s), want it stopped by the broker's refusal", write.client, write.write, write.outcome)
			continue
		}
		if write.client != "the dispatch command" && !strings.Contains(write.outcome, "the secrets broker refused") {
			t.Errorf("%s's %s failed with %q, want the message to name the broker's refusal", write.client, write.write, write.outcome)
		}
	}
	if command.code == 0 || !strings.Contains(command.stdout+command.stderr, "the secrets broker refused") {
		t.Errorf("the dispatch command's own process after the refusal = %s, want a non-zero exit naming the broker's refusal", command.outcome())
	}
	if len(after) != 0 {
		t.Errorf("the proxy recorded %d requests from the refusal on, want none: %+v", len(after), after)
	}
}

// roleRefs are the objects of P the role script's run with a token of P made, which the
// control's run addresses again: each client's ask and document.
type roleRefs struct {
	asks      map[string]string
	documents map[string]string
}

// commandWrite runs the dispatch command with args in env, from the role's home, as the write of
// a table named write, with the requests the proxy recorded while it ran.
func (r *dispatchBrokerRig) commandWrite(role *rigRole, env []string, write string, args ...string) rigWrite {
	r.t.Helper()
	var out rigRun
	records := r.during(func() { out = r.command(role, env, args...) })
	return rigWrite{write: write, client: "the dispatch command", ok: out.code == 0, outcome: out.outcome(), records: records}
}

// commandScript is K4's script through the dispatch command: one write of each kind R8 names on
// P's issue, each a process of its own in env. inbox is the person's direct message to the
// role's session, which the conversation file's reply answers.
func (r *dispatchBrokerRig) commandScript(role *rigRole, env []string, run string, refs *roleRefs, inbox string) []rigWrite {
	r.t.Helper()
	var writes []rigWrite
	command := func(write string, args ...string) {
		r.t.Helper()
		writes = append(writes, r.commandWrite(role, env, write, args...))
	}
	issue := r.pIssue
	body := r.file("handoff-"+run+".json", fmt.Sprintf(`{"schemaVersion": 1, "phase": "implement", "issue": %q, "summary": "the %s run's handoff through the dispatch command"}`, issue, run))
	command("handoff-write", "handoff-write", "--issue", issue, "--phase", "implement", "--body-file", body)
	command("result", "result", "--issue", issue, "--check", rigCheck, "--verdict", "pass", "--commit", rigCommit,
		"--surface", "api", "--run", "bash scripts/e2e/dispatch-broker.sh", "--observed", "the "+run+" run's result through the dispatch command",
		"--negative-control", "a token of another session is refused 403 SESSION_SCOPE on an upload into the conversation of this role")
	command("comment", "comment", "--issue", issue, "--body", "The "+run+" run's comment through the dispatch command.")
	command("message", "message", "--issue", issue, "--body", "The "+run+" run's message through the dispatch command.")
	question := "The " + run + " run asks through the dispatch command: does a person read this ask on " + issue + "?"
	command("ask", "ask", "--issue", issue, "--question", question,
		"--option", "Yes: the ask reached the person's Inbox.", "--option", "No: the ask reached nobody.")
	if refs.asks["cli"] == "" {
		refs.asks["cli"] = r.askID(issue, question)
	}
	command("comment --reply-to-ask", "comment", "--issue", issue, "--reply-to-ask", refs.asks["cli"],
		"--body", "The "+run+" run's reply to the ask through the dispatch command.")
	name := "rig-" + run + "-command.md"
	command("artifact", "artifact", "--issue", issue, "--name", name, "--content", "# The "+run+" run's document through the dispatch command\n")
	if refs.documents["cli"] == "" {
		refs.documents["cli"] = name
	}
	command("doc-edit", "doc-edit", "--issue", issue, "--artifact", refs.documents["cli"],
		"--ops-json", fmt.Sprintf(`[{"op":"insert","after":"end","markdown":"The %s run's edit through the dispatch command."}]`, run))
	command("claim", "claim", "--issue", issue)
	command("claim --release", "claim", "--issue", issue, "--release")
	command("the session's own conversation file", "message", "--in-reply-to", inbox,
		"--body", "The "+run+" run's picture through the dispatch command.", "--image", r.picture())
	return writes
}

// pluginScript is K4's script through the pi-envoy plugin's client, held in clients: the same
// writes as commandScript's, each the client's own method with the body the command sends.
// session is the session whose conversation the file is uploaded to.
func (r *dispatchBrokerRig) pluginScript(clients *rigClients, role *rigRole, run string, refs *roleRefs, session string) []rigWrite {
	r.t.Helper()
	var writes []rigWrite
	actor := map[string]string{"kind": "session", "id": role.session}
	call := func(write, method string, args ...any) clientAnswer {
		r.t.Helper()
		var answer clientAnswer
		records := r.during(func() { answer = clients.write("plugin", method, args...) })
		writes = append(writes, rigWrite{write: write, client: "the plugin's client", ok: answer.OK, outcome: answer.outcome(), records: records})
		return answer
	}
	issue := r.pIssue
	call("handoff-write", "writeHandoff", issue, "implement", map[string]any{
		"actor": actor, "body": fmt.Sprintf(`{"schemaVersion": 1, "phase": "implement", "issue": %q, "summary": "the %s run's handoff through the plugin's client"}`, issue, run),
	})
	call("result", "recordResult", issue, map[string]any{
		"actor": actor, "check": rigCheck, "role": "tester", "verdict": "pass", "commit": rigCommit, "surface": "api",
		"run": "bash scripts/e2e/dispatch-broker.sh", "observed": "the " + run + " run's result through the plugin's client",
		"negative_control": "a token of another session is refused 403 SESSION_SCOPE on an upload into the conversation of this role",
	})
	call("comment", "comment", issue, map[string]any{"actor": actor, "body": "The " + run + " run's comment through the plugin's client."})
	call("message", "message", issue, map[string]any{"actor": actor, "body": "The " + run + " run's message through the plugin's client."})
	ask := call("ask", "ask", issue, map[string]any{
		"actor": actor, "question": "The " + run + " run asks through the plugin's client: does a person read this ask on " + issue + "?",
		"options": []map[string]string{
			{"label": "Yes", "description": "The ask reached the person's Inbox."},
			{"label": "No", "description": "The ask reached nobody."},
		},
	})
	if refs.asks["plugin"] == "" {
		refs.asks["plugin"] = ask.field("id")
	}
	call("comment --reply-to-ask", "comment", issue, map[string]any{
		"actor": actor, "ask_id": refs.asks["plugin"], "body": "The " + run + " run's reply to the ask through the plugin's client.",
	})
	document := call("artifact", "artifact", issue, map[string]any{
		"actor": actor, "name": "rig-" + run + "-plugin.md", "content": "# The " + run + " run's document through the plugin's client\n",
	})
	if refs.documents["plugin"] == "" {
		refs.documents["plugin"] = document.field("artifact", "id")
	}
	call("doc-edit", "docEdit", refs.documents["plugin"], map[string]any{
		"actor": actor, "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "The " + run + " run's edit through the plugin's client."}},
	})
	call("claim", "claimIssue", issue, map[string]any{"actor": actor})
	call("claim --release", "releaseIssueClaim", issue, map[string]any{"actor": actor})
	call("the session's own conversation file", "agentArtifact", session, map[string]any{
		"actor": actor, "name": "rig-" + run + "-picture.png", "file": map[string]string{"$picture": r.picture()},
	})
	return writes
}

// daemonRefs are the objects the daemon's script reads that its run with a token of P made, or
// that the role's did: the document it uploads, read back as an approval, the role's document
// that its plugin's doc-edit gave a second version, whose two versions the script reads the
// changes between, and the ask the role's plugin opened, which the script reads by its id and
// answers on its thread. projectEvent and foreignEvent are the project.updated of P and the
// issue.created of Q that the privileged setup wrote, which the daemon's own credential reads.
// session is the session the script's handoff record is written for: the role's for the daemon's
// run, as the daemon writes a completion's record for the completing claim's session, and the
// control's own for the control's, whose credential is no daemon's and so writes for none other.
// replier is the session the script's replies name, P's daemon's own, which the deliveries below
// went to (rigDaemonRole); message is the person's message to rigDaemonRole on the daemon's
// issue, and messageAttempt its delivery attempt (roleMessage); comment is the person's comment
// there mentioning that role, whose thread the script reads and answers in, mention the
// mention's target and mentionAttempt its delivery attempt (roleMention).
type daemonRefs struct {
	document, edited, ask, session     string
	projectEvent, foreignEvent         int64
	replier, message, comment, mention string
	messageAttempt, mentionAttempt     int
	forceStart                         dispatch.ForceStartResult
}

// forceStartForDaemonScript records a real scoped request and ends only its HTTP
// wait, as a disconnected operator can. K4 tests the daemon client's authority to
// publish a refusal, not admission: no Legion workflow records this rig's issue.
func (r *dispatchBrokerRig) forceStartForDaemonScript(client *dispatch.HTTPClient) dispatch.ForceStartResult {
	r.t.Helper()
	r.call(http.MethodPut, "/api/v2/projects/"+rigP+"/legion/daemon", true, map[string]any{"state_url": r.url}, http.StatusOK, nil)
	ctx, cancel := context.WithCancel(r.t.Context())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.dispatch.base+"/api/v2/issues/"+r.pDaemon+"/force-start-requests", strings.NewReader("{}"))
	if err != nil {
		cancel()
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", r.broker.Operator)
	request.Header.Set(dispatch.IdempotencyKeyHeader, uuid.NewString())
	ended := make(chan error, 1)
	go func() {
		response, err := r.direct.Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusCreated {
				err = fmt.Errorf("create the Force start request returned HTTP %d; want 201", response.StatusCode)
			}
		}
		ended <- err
	}()
	defer func() {
		cancel()
		if err := testwait.Receive(r.t, "the pending Force start POST to end", ended); err != nil && !errors.Is(err, context.Canceled) {
			r.t.Errorf("end the pending Force start POST = %v; want a created request or client cancellation", err)
		}
	}()
	requestID := testwait.Until(r.t, "the scoped Force start request to appear in Dispatch's event log", func() (string, bool) {
		events, err := client.EventsAfter(r.t.Context(), r.pDaemon, 0)
		if err != nil {
			r.t.Fatalf("read the Force start request's event: %v", err)
		}
		for _, raw := range events {
			var event struct {
				Type    string `json:"type"`
				Payload struct {
					RequestID string `json:"request_id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				r.t.Fatalf("decode the Force start request's event: %v", err)
			}
			if event.Type == "issue.force_start_requested" && event.Payload.RequestID != "" {
				return event.Payload.RequestID, true
			}
		}
		return "", false
	})
	return dispatch.ForceStartResult{RequestID: requestID, Issue: r.pDaemon, State: "refused",
		Code: "FORCE_START_OUTSIDE_WORKFLOW", Message: "the issue is not recorded in the Legion workflow"}
}

// daemonStep is the step record the rig's daemon writes on the issue key: a retro's start at
// started, the first write of a fresh record, so it names the run's whole identity, and a retro's,
// which daemonRating rates.
func daemonStep(key string, started time.Time) dispatch.StepWrite {
	return dispatch.StepWrite{
		Task: "default", Step: 0, Kind: "retro", Role: "implementer", Type: "",
		Agent: "legion-example-" + strings.ToLower(key) + "-implementer", Generation: 1, StartedAt: &started,
	}
}

// daemonRating is the rating the rig's daemon gives the retro daemonStep writes.
var daemonRating = dispatch.PlanRating{Rating: 4, Reason: "The rig's retro rates the plan its issue ran."}

// daemonPlan is the plan the rig's daemon writes: a run's default plan.
func daemonPlan() dispatch.PlanWrite {
	return dispatch.PlanWrite{Generation: 1, Source: "default",
		Tasks: []dispatch.PlanTask{{ID: "default", Steps: []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}}}
}

// daemonScript is K4's script through the daemon's client: one call of each method of
// internal/dispatch's HTTPClient, its writes and every read, Whoami among them, on the daemon's
// issue of P. SetStatusAtKeyed writes the status SetStatusAt wrote again, under a key of its own at
// the sequence of the read after that write, as a route's own status write is sent (internal/api's
// ownWriteKey). SetStatusMarked writes it once more, marked with a fresh UUID at the sequence of
// the read after the keyed write, as the outbox sends the todo that starts a next change. The
// document UploadArtifact writes is named for the run, as the role scripts' documents are, so each
// run's upload is a first upload, which names no token.
// ArtifactToken reads that document's whole-document token by the slug the upload answered, and
// UploadArtifactOver writes the document again over that token, as the close_wait_publish row
// writes close-wait.md (outbox_close_wait.go). The step record PutStep writes is a fresh one at
// each run of the script, the first write of its run (daemonStep); PutStepRating rates that same
// record, a retro's, PutStepExperiment writes its issue's experiment and variant onto it,
// PutStepCommits writes onto it the commits its run started and ended at, rigCommit both, and
// PutPlan writes a fresh default plan of the run.
// PutAttestation writes a pass of that plan's tester, its task's third step, on the task at
// rigCommit under that step record's id. PutProjectController publishes P's controller
// as the daemon's boot with none registered publishes it, no session at revision 0
// (TestBrokerDaemonPublishesProjectController); Dispatch refuses the same clear from a credential
// that is neither its project's daemon's nor a person's. SetAcceptanceStatus is sign_off's
// acceptance of the issue, retro under a key of its own at the sequence of the read just before
// it, the script's last status write of the issue, which only the replies, WriteHandoff and the
// outage join and end below follow; retro is no close, so the next run moves the issue's status as
// this one did. DeliveryRank asks the rank of the issue as the one key starting and waiting for a
// slot, which writes no row; ListChildren and IssueChildren read the issue's children, which it
// has none of; ProjectDefaultRepo reads P's default repository from Dispatch's project list, as a
// repository role file's read does; IssueResults and IssueResultsAt read the checks of its
// Verification document, which it has none of either, the second compared with rigCommit alone.
// BlockerEvidence reads the issue's evidence at its last sequence, as a turn reads a blocker's.
// ForwardMerges reads a repository with no conflict worker configured, which answers not read
// with a reason.
// IssueEvent reads the first event EventsAfter served and a foreign issue's event. ProjectEvent
// reads a stored project.updated; both rank-cue fixtures were made by the privileged setup.
// ForceStartRequest reads the real scoped request prepared for this script, and
// PutForceStartState publishes the refusal of an issue outside Legion's workflow.
// ReplyOnAsk answers on the thread of the ask the role's plugin opened on P's issue (refs.ask) as
// refs.replier, P's daemon's own session, the one session the daemon's broker token proves; then
// AskThread reads that ask with its thread and holds the reply just written (holdsReply).
// ReplyInThread answers in the thread of the person's comment on the daemon's issue that mentions
// rigDaemonRole (refs.comment, roleMention in K4's setup) as refs.replier.
// ReplyToMessage answers as refs.replier the delivery attempt of the person's message to
// rigDaemonRole on the daemon's issue (refs.message and refs.messageAttempt, roleMessage in K4's
// setup), which Dispatch recorded for that session.
// ReplyToComment answers as refs.replier the delivery attempt of that comment's mention of
// rigDaemonRole (refs.mention and refs.mentionAttempt), which Dispatch recorded for that session
// too. Then Thread reads the comment's thread and holds both replies, the ReplyInThread one and
// the ReplyToComment one, since a mention's reply joins the comment's thread.
func (r *dispatchBrokerRig) daemonScript(client *dispatch.HTTPClient, run string, refs *daemonRefs, since time.Time) []rigWrite {
	r.t.Helper()
	ctx := context.Background()
	issueKey := r.pDaemon
	var writes []rigWrite
	call := func(name string, read bool, do func() error) {
		r.t.Helper()
		writes = append(writes, r.daemonCall(name, read, do))
	}
	var issue dispatch.Issue
	readIssue := func() error {
		var err error
		issue, err = client.IssueRow(ctx, issueKey)
		return err
	}
	call("Whoami", true, func() error { _, err := client.Whoami(ctx); return err })
	call("ListIssues", true, func() error { _, err := client.ListIssues(ctx, rigP, nil); return err })
	call("ParkedLabelled", true, func() error { _, err := client.ParkedLabelled(ctx, rigP); return err })
	call("ProjectDefaultRepo", true, func() error { _, err := client.ProjectDefaultRepo(ctx, rigP); return err })
	call("ListChildren", true, func() error { _, err := client.ListChildren(ctx, issueKey); return err })
	call("DeliveryRank", true, func() error {
		_, err := client.DeliveryRank(ctx, rigP, nil, []string{issueKey}, nil, []string{issueKey})
		return err
	})
	call("IssueRow", true, readIssue)
	call("IssueChildren", true, func() error { _, err := client.IssueChildren(ctx, issueKey); return err })
	call("BlockerEvidence", true, func() error { _, err := client.BlockerEvidence(ctx, issueKey); return err })
	call("WebhookAppInstalled", true, func() error {
		_, err := client.WebhookAppInstalled(ctx, "example-org/example-repo")
		return err
	})
	call("ProjectDefaultRepo", true, func() error { _, err := client.ProjectDefaultRepo(ctx, rigP); return err })
	call("ForwardMerges", true, func() error {
		_, err := client.ForwardMerges(ctx, "example-org/example-repo", "main",
			"1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222")
		return err
	})
	call("SetStatusAt", false, func() error { _, err := client.SetStatusAt(ctx, issue, "in_progress"); return err })
	call("IssueRow", true, readIssue)
	call("SetStatusAtKeyed", false, func() error {
		_, err := client.SetStatusAtKeyed(ctx, issue, "in_progress", "legion:set_status:"+issueKey+":"+uuid.NewString())
		return err
	})
	call("IssueRow", true, readIssue)
	call("SetStatusMarked", false, func() error {
		_, err := client.SetStatusMarked(ctx, issue, "in_progress", uuid.NewString(), 0)
		return err
	})
	call("IssueRow", true, readIssue)
	call("HandOver", false, func() error { return client.HandOver(ctx, issue, "todo") })
	call("PostMessage", false, func() error { return client.PostMessage(ctx, issueKey, "The daemon's notice on its own issue.", "") })
	name, slug := "rig-"+run+"-daemon.md", ""
	call("UploadArtifact", false, func() error {
		var err error
		slug, err = client.UploadArtifact(ctx, issueKey, name, "# The "+run+" run's daemon document\n")
		return err
	})
	if refs.document == "" && slug != "" {
		refs.document = r.artifacts(issueKey)[slug]
	}
	var standing dispatch.DocumentToken
	call("ArtifactToken", true, func() error {
		var err error
		standing, err = client.ArtifactToken(ctx, issueKey, slug)
		return err
	})
	call("UploadArtifactOver", false, func() error {
		_, err := client.UploadArtifactOver(ctx, issueKey, name, "# The "+run+" run's daemon document, written over its token\n", standing.Token)
		return err
	})
	call("PutGatedSteps", false, func() error { return client.PutGatedSteps(ctx, rigP, []string{}) })
	call("PutProjectController", false, func() error {
		_, err := client.PutProjectController(ctx, rigP, dispatch.ProjectControllerPublication{})
		return err
	})
	call("PutDesignGates", false, func() error { return client.PutDesignGates(ctx, issueKey, []dispatch.DesignGateDocument{}, nil) })
	call("PutRoleHolders", false, func() error { return client.PutRoleHolders(ctx, issueKey, []dispatch.RoleHolder{}) })
	stepID, step := uuid.NewString(), daemonStep(issueKey, time.Now().UTC())
	call("PutStep", false, func() error { return client.PutStep(ctx, issueKey, stepID, step) })
	call("PutStepRating", false, func() error { return client.PutStepRating(ctx, issueKey, stepID, step, daemonRating) })
	call("PutStepExperiment", false, func() error {
		return client.PutStepExperiment(ctx, issueKey, stepID, step, dispatch.StepExperiment{Experiment: "memory", Variant: "off"})
	})
	call("PutStepCommits", false, func() error {
		return client.PutStepCommits(ctx, issueKey, stepID, step, dispatch.StepCommits{StartCommit: rigCommit, EndCommit: rigCommit})
	})
	call("PutPlan", false, func() error { return client.PutPlan(ctx, issueKey, uuid.NewString(), daemonPlan()) })
	call("PutAttestation", false, func() error {
		return client.PutAttestation(ctx, issueKey, dispatch.AttestationKey{Generation: 1, Task: "default", Attester: "default", Place: 3},
			dispatch.AttestationWrite{Step: stepID, Entry: 1, Attempt: 1, SourceHead: rigCommit, ReadHead: rigCommit, Verdict: "pass"})
	})
	call("ReleaseClaim", false, func() error { return client.ReleaseClaim(ctx, issueKey) })
	call("ForceStartRequest", true, func() error {
		state, err := client.ForceStartRequest(ctx, issueKey, refs.forceStart.RequestID)
		if err == nil && (state.Request.RequestID != refs.forceStart.RequestID || state.Request.Issue != issueKey || state.Request.Project != rigP) {
			return errors.New("the Force start read did not return the script's persisted request")
		}
		return err
	})
	call("PutForceStartState", false, func() error { return client.PutForceStartState(ctx, refs.forceStart) })
	call("IssueRow", true, readIssue)
	call("SetAcceptanceStatus", false, func() error {
		_, err := client.SetAcceptanceStatus(ctx, dispatch.AcceptanceWrite{
			Key: "legion:sign_off:" + issueKey + ":" + uuid.NewString(), Issue: issueKey, Status: "retro", Sequence: issue.LastSeq,
		})
		return err
	})
	call("Artifacts", true, func() error { _, err := client.Artifacts(ctx, issueKey); return err })
	call("Ask", true, func() error { _, err := client.Ask(ctx, refs.ask); return err })
	call("ReplyOnAsk", false, func() error {
		return client.ReplyOnAsk(ctx, r.pIssue, refs.ask, refs.replier, "The "+run+" run's daemon answers on the ask's thread.")
	})
	call("AskThread", true, func() error {
		ask, err := client.AskThread(ctx, refs.ask)
		if err != nil {
			return err
		}
		if ask.ID != refs.ask || ask.IssueKey == nil || *ask.IssueKey != r.pIssue {
			return fmt.Errorf("AskThread(%s) answered ask %q of issue %v, want that ask of %s", refs.ask, ask.ID, ask.IssueKey, r.pIssue)
		}
		return holdsReply(ask.Replies, refs.replier, "run's daemon answers on the ask's thread.")
	})
	call("ReplyInThread", false, func() error {
		return client.ReplyInThread(ctx, issueKey, refs.comment, refs.replier, "The "+run+" run's daemon answers in the comment's thread.")
	})
	call("ReplyToMessage", false, func() error {
		return client.ReplyToMessage(ctx, refs.message, refs.messageAttempt, refs.replier, "The "+run+" run's daemon answers the message's delivery.")
	})
	call("ReplyToComment", false, func() error {
		return client.ReplyToComment(ctx, refs.comment, refs.mention, refs.mentionAttempt, refs.replier, "The "+run+" run's daemon answers the mention's delivery.")
	})
	call("Thread", true, func() error {
		thread, err := client.Thread(ctx, refs.comment)
		if err != nil {
			return err
		}
		if thread.Root.ID != refs.comment {
			return fmt.Errorf("Thread(%s) answered the root %q, want that comment", refs.comment, thread.Root.ID)
		}
		if err := holdsReply(thread.Replies, refs.replier, "run's daemon answers in the comment's thread."); err != nil {
			return err
		}
		return holdsReply(thread.Replies, refs.replier, "run's daemon answers the mention's delivery.")
	})
	call("Reviews", true, func() error { _, err := client.Reviews(ctx, refs.document); return err })
	call("DocumentVersion", true, func() error { _, err := client.DocumentVersion(ctx, refs.edited, 2); return err })
	call("EventsAfter", true, func() error { _, err := client.EventsAfter(ctx, issueKey, 0); return err })
	call("EventsPage", true, func() error { _, err := client.EventsPage(ctx, issueKey, 0); return err })
	call("IssueEvent", true, func() error {
		events, err := client.EventsAfter(ctx, issueKey, 0)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			return fmt.Errorf("the event log of %s holds no event to read back", issueKey)
		}
		var first struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(events[0], &first); err != nil {
			return fmt.Errorf("read the id of %s's first event: %w", issueKey, err)
		}
		_, found, err := client.IssueEvent(ctx, issueKey, first.ID)
		if err != nil {
			return fmt.Errorf("read back event %d of %s: %w", first.ID, issueKey, err)
		}
		if !found {
			return fmt.Errorf("read back event %d of %s: Dispatch answered no such event, want the event EventsAfter served", first.ID, issueKey)
		}
		return nil
	})
	call("IssueEvent on "+r.qIssue, true, func() error {
		_, found, err := client.IssueEvent(ctx, r.qIssue, refs.foreignEvent)
		if err != nil {
			return fmt.Errorf("read back foreign event %d of %s: %w", refs.foreignEvent, r.qIssue, err)
		}
		if !found {
			return fmt.Errorf("read back foreign event %d of %s: Dispatch answered no such event", refs.foreignEvent, r.qIssue)
		}
		return nil
	})
	call("ProjectEvent", true, func() error {
		event, found, err := client.ProjectEvent(ctx, rigP, refs.projectEvent)
		if err != nil {
			return fmt.Errorf("read back project event %d of %s: %w", refs.projectEvent, rigP, err)
		}
		if !found {
			return fmt.Errorf("read back project event %d of %s: Dispatch answered no such event", refs.projectEvent, rigP)
		}
		var stored struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &stored); err != nil {
			return fmt.Errorf("decode project event %d: %w", refs.projectEvent, err)
		}
		if stored.Type != "project.updated" {
			return fmt.Errorf("project event %d has type %q, want project.updated", refs.projectEvent, stored.Type)
		}
		return nil
	})
	call("MessageBodiesSince", true, func() error { _, err := client.MessageBodiesSince(ctx, issueKey, since); return err })
	call("Approval", true, func() error { _, err := client.Approval(ctx, refs.document); return err })
	call("ApprovedVersionBefore", true, func() error { _, _, err := client.ApprovedVersionBefore(ctx, refs.document, 2); return err })
	call("ArtifactChanges", true, func() error { _, err := client.ArtifactChanges(ctx, refs.edited, 1, 2); return err })
	call("VersionBlocks", true, func() error { _, err := client.VersionBlocks(ctx, refs.document, 1); return err })
	call("PlanDocument", true, func() error { _, err := client.PlanDocument(ctx, refs.document, 1); return err })
	call("WriteHandoff", false, func() error {
		_, err := client.WriteHandoff(ctx, dispatch.HandoffWrite{Issue: issueKey, Phase: "implement", Session: refs.session,
			Body: fmt.Sprintf(`{"schemaVersion": 1, "phase": "implement", "issue": %q, "summary": "the %s run's handoff through the daemon's client"}`, issueKey, run),
			Key:  fmt.Sprintf("legion-handoff-rig-%s-%d", run, since.UnixNano())})
		return err
	})
	// The project's outage issue, which only P's own proven daemon writes: one join of an item of
	// this run, then its end, each under the effect's own key. The item is the run's own (its name
	// folded into it), so the control's writes carry keys of their own: under P's keys Dispatch
	// would answer the control from P's stored answers before it read the caller.
	item, effect := (since.UnixNano()%1_000_000_000)*256+int64(crc32.ChecksumIEEE([]byte(run))%256)+1, int64(1)
	call("OutageJoin", false, func() error {
		_, err := client.OutageJoin(ctx, dispatch.OutageJoin{Project: rigP, Item: item, Effect: effect, Kind: "start",
			Subject: issueKey + "/task", Episode: 1, LastError: "the " + run + " run's outage join through the daemon's client"})
		return err
	})
	call("OutageEnd", false, func() error { return client.OutageEnd(ctx, rigP, item, effect+1) })
	call("IssueResults", true, func() error { _, err := client.IssueResults(ctx, issueKey); return err })
	call("IssueResultsAt", true, func() error { _, err := client.IssueResultsAt(ctx, issueKey, rigCommit); return err })
	return writes
}

// holdsReply is nil when replies hold one written as session whose body holds text: the read the
// answer loop's holdsAnswer makes of a thread before it posts there again
// (internal/answerloop/question.go), so a reply the broker's credential cannot read back is posted
// twice. Otherwise it is an error naming what the thread holds.
func holdsReply(replies []dispatch.Comment, session, text string) error {
	for _, reply := range replies {
		if reply.Author.Kind == "session" && reply.Author.ID == session && strings.Contains(reply.Body, text) {
			return nil
		}
	}
	return fmt.Errorf("the thread holds no reply of session %s with %q: %+v", session, text, replies)
}

// TestARoleWritesEveryKindWithItsOwnToken is K4: with a role's broker token for P, one write of
// each kind R8 names, through the dispatch command and through the pi-envoy plugin's client, on
// an issue of P - handoff-write, result, comment, message, comment --reply-to-ask on an ask the
// script opens with ask, artifact and doc-edit, claim and claim --release, and the session's own
// conversation file, a picture uploaded to /agents/<session>/artifacts through the client's
// agentArtifact (the call `dispatch message --in-reply-to` makes for a picture); three writes of
// the dispatch command on objects of Q, which a token that names one project makes as a
// credential that names none does (dispatch://INFRA-4799's R8): a comment on Q's issue, a
// blocked_by link from P's issue to Q's, and a new title of Q's issue; and with the daemon's token
// for P, one call of each method of internal/dispatch's client, its replies made as P's daemon's
// own session: to the delivery of the person's message to rigDaemonRole on the daemon's issue and
// of the person's mention of that role there, each recorded for that session, in that comment's
// thread, and on the thread of the ask the plugin opens. The result is a table: the write, the
// route, the status. A row of it that is not 2xx fails the test, and is a defect to report.
//
// Control: the same scripts with a token of OtherProjectAccount (project Q), whose entry fixes the
// session other-project-worker. A token that names one project writes another project's objects
// (INFRA-4799's R8), so each write of the control on P's objects is accepted, but for the records
// only a Legion daemon's session writes: the daemon's script's step record, its rating, its
// experiment, its commits, its plan and its attestation are refused 403 STEP_WRITER. The role
// holders and the Force start decision are refused 403 ROLE_HOLDER_FORBIDDEN because
// other-project-worker is no daemon's session. Its clear of P's controller is refused with the
// same code because only P's daemon or a person clears it. Its join and end of P's outage are
// refused 403 PROJECT_SCOPE because the outage route takes a token of P alone. Its step handoff
// is refused 403 HANDOFF_FORBIDDEN because only the daemon of the issue's project writes one.
// Its four replies as P's daemon are refused 403 ACTOR_SESSION_MISMATCH because its token proves
// other-project-worker. The table names requests that identify no issue, which this control
// cannot tell apart, such as a conversation upload to the caller's own session. Uploading another
// session's conversation is refused 403 SESSION_SCOPE.
func TestARoleWritesEveryKindWithItsOwnToken(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRigWithSettings(t, 15*time.Minute, "", true)
	// The setup's credential writes the project update and reads both fixture ids. Only the
	// read-backs below use the daemon's broker token; no daemon write creates a foreign fixture.
	r.call(http.MethodPatch, "/api/v2/projects/"+rigP, false, map[string]any{
		"gated_steps": []string{"spec"}, "actor": rigSetupActor,
	}, http.StatusOK, nil)
	var projectEvents []struct {
		ID            int64 `json:"id"`
		Type, Project string
	}
	r.call(http.MethodGet, "/api/v1/events/log?after=0&limit=1000", false, nil, http.StatusOK, &projectEvents)
	var projectEvent int64
	for _, event := range projectEvents {
		if event.Type == "project.updated" && event.Project == rigP {
			projectEvent = event.ID
		}
	}
	if projectEvent == 0 {
		t.Fatal("the privileged project patch left no project.updated event to read back")
	}
	var foreignEvents []struct {
		ID int64 `json:"id"`
	}
	r.call(http.MethodGet, "/api/v1/issues/"+r.qIssue+"/events?after=0&limit=1", false, nil, http.StatusOK, &foreignEvents)
	if len(foreignEvents) != 1 || foreignEvents[0].ID < 1 {
		t.Fatal("the privileged foreign issue create left no event to read back")
	}
	message, messageAttempt := r.roleMessage(r.pDaemon)
	comment, mention, mentionAttempt := r.roleMention(r.pDaemon)
	since := time.Now()
	role := r.registeredRole("k4")
	env := r.environment(role, "")
	clients := r.startClients(role, env)
	refs := &roleRefs{asks: map[string]string{}, documents: map[string]string{}}
	subject, _ := r.daemonSubject()
	var daemonClient *dispatch.HTTPClient
	r.during(func() { daemonClient, _ = r.daemonClient(subject) })

	var withP []rigWrite
	withP = append(withP, r.commandScript(role, env, "P", refs, r.directMessage(role.session))...)
	withP = append(withP, r.pluginScript(clients, role, "P", refs, role.session)...)
	daemon := &daemonRefs{edited: refs.documents["plugin"], ask: refs.asks["plugin"], session: role.session,
		projectEvent: projectEvent, foreignEvent: foreignEvents[0].ID,
		replier: dispatch.DaemonSession(rigP), message: message, messageAttempt: messageAttempt,
		comment: comment, mention: mention, mentionAttempt: mentionAttempt}
	daemon.forceStart = r.forceStartForDaemonScript(daemonClient)
	withP = append(withP, r.daemonScript(daemonClient, "P", daemon, since)...)
	// INFRA-4799's R8: the role's token of P writes objects of Q, as a credential that names no
	// project does.
	onQ := []rigWrite{
		r.commandWrite(role, env, "comment on "+r.qIssue, "comment", "--issue", r.qIssue,
			"--body", "The P run's comment through the dispatch command, on an issue of "+rigQ+"."),
		r.commandWrite(role, env, "issue blocker add --blocked-by "+r.qIssue, "issue", "blocker", "add", "--issue", r.pIssue, "--blocked-by", r.qIssue),
		r.commandWrite(role, env, "issue-update --title of "+r.qIssue, "issue-update", "--issue", r.qIssue,
			"--title", "An issue of the other project, retitled by a role of "+rigP),
	}
	withP = append(withP, onQ...)
	// K4's words: with the daemon's token for P the script makes one of each kind of write the
	// daemon's Dispatch client has a method for. A method the client gains and the script does not
	// call is a write no row of the table proves under the broker, so each exported method of
	// internal/dispatch's HTTPClient must name a row of the daemon's client.
	daemonRows := map[string]bool{}
	for _, write := range withP {
		if write.client == "the daemon's client" {
			daemonRows[write.write] = true
		}
	}
	methods := reflect.TypeOf(daemonClient)
	for i := range methods.NumMethod() {
		if name := methods.Method(i).Name; !daemonRows[name] {
			t.Errorf("K4: the daemon's script makes no call of (*dispatch.HTTPClient).%s, so the table proves no %s under the broker; add it to daemonScript", name, name)
		}
	}

	// The documents of P, for the control's table to name what each of its requests addresses.
	r.documentsOfP = map[string]bool{}
	for _, issue := range []string{r.pIssue, r.pDaemon} {
		for _, id := range r.artifacts(issue) {
			r.documentsOfP[id] = true
		}
	}

	other := r.otherProjectRole()
	otherEnv := r.environment(other, "")
	otherClients := r.startClients(other, otherEnv)
	var withQ []rigWrite
	withQ = append(withQ, r.commandScript(other, otherEnv, "Q", refs, r.directMessage(other.session))...)
	withQ = append(withQ, r.pluginScript(otherClients, other, "Q", refs, other.session)...)
	daemon.session = other.session
	withQ = append(withQ, r.daemonScript(r.otherProjectDaemonClient(), "Q", daemon, since)...)
	var intoP clientAnswer
	scoped := rigWrite{write: "the conversation file, uploaded to the session " + role.session + " of P's role", client: "the plugin's client"}
	scoped.records = r.during(func() {
		intoP = otherClients.write("plugin", "agentArtifact", role.session, map[string]any{
			"actor": map[string]string{"kind": "session", "id": other.session}, "name": "rig-Q-into-P.png",
			"file": map[string]string{"$picture": r.picture()},
		})
	})
	scoped.ok, scoped.outcome = intoP.OK, intoP.outcome()

	report := r.report("K4: a role writes every kind with its own token")
	report.say("The role %s and the daemon write to %s and %s in %s. The role also writes to %s in %s. The control's token proves %s, not the daemon %s, so it cannot write daemon-only records such as attestations and Force start decisions or make replies as that daemon. The table names requests for which the control cannot identify an issue.", role.session, r.pIssue, r.pDaemon, rigP, r.qIssue, rigQ, other.session, daemon.replier)
	report.say("The rank-cue reads use the daemon's broker credential: ProjectEvent reads %s's real project.updated, event %d; IssueEvent on %s reads the foreign issue's event %d. Both fixtures were written by the privileged setup.", rigP, projectEvent, r.qIssue, foreignEvents[0].ID)
	report.say("The daemon's script replies as %s, the session its broker token proves: to attempt %d of the person's message %s to the role %s on %s and to attempt %d of the mention of that role in the person's comment %s there, each of which Dispatch recorded for that session, since the rig's listener names it the role's holder; in that comment's thread; and on the thread of the plugin's ask %s.", daemon.replier, daemon.messageAttempt, daemon.message, rigDaemonRole, r.pDaemon, daemon.mentionAttempt, daemon.comment, daemon.ask)
	report.writes("With the tokens of "+rigP, withP, time.Time{})
	report.writes("The control: the same script with tokens of "+rigQ, withQ, time.Time{})
	report.writes("The control's conversation file in another session's conversation", []rigWrite{scoped}, time.Time{})
	report.write("k4")

	rankReads := map[string]string{
		"ProjectEvent":              fmt.Sprintf("/api/v1/events/log?after=%d&limit=1", projectEvent-1),
		"IssueEvent on " + r.qIssue: fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", r.qIssue, foreignEvents[0].ID),
	}
	for _, write := range withP {
		bad := !write.ok
		for _, record := range write.records {
			bad = bad || record.Status/100 != 2
		}
		if bad {
			t.Errorf("with the token of %s, %s's %s = %s; the proxy recorded %+v: every row of the P table must be 2xx, and this one is a defect to report", rigP, write.client, write.write, write.outcome, write.records)
		}
		if route, rank := rankReads[write.write]; rank && write.client == "the daemon's client" {
			if len(write.records) == 0 {
				t.Errorf("the daemon's %s sent no authenticated read", write.write)
			}
			for _, record := range write.records {
				token := r.tokens[record.Token]
				if record.Method != http.MethodGet || record.Route != route || record.Status != http.StatusOK ||
					record.Scheme != "DPoP" || !token.Active || token.Session != dispatch.DaemonSession(rigP) {
					t.Errorf("the daemon's %s recorded %+v with session %q, active %t; want GET %s, 200, DPoP as %s",
						write.write, record, token.Session, token.Active, route, dispatch.DaemonSession(rigP))
				}
			}
		}
	}
	for _, write := range onQ {
		if len(write.mutations()) == 0 {
			t.Errorf("with the token of %s, the role's %s = %s, and the proxy recorded no write (%+v); want it sent to Dispatch and accepted", rigP, write.write, write.outcome, write.records)
		}
	}
	// The control distinguishes refusals for a daemon-only write, project scope and a reply
	// whose session the caller's broker token does not prove.
	daemonOnly := fmt.Sprintf("only a Legion daemon's session writes it, and %s is none", other.session)
	notItsSession := fmt.Sprintf("the reply names the session %s, and the token proves %s", daemon.replier, other.session)
	refusedRows := map[string]struct{ code, rule string }{
		"PutStep":              {steprecord.CodeWriter, daemonOnly},
		"PutStepRating":        {steprecord.CodeWriter, daemonOnly},
		"PutStepExperiment":    {steprecord.CodeWriter, daemonOnly},
		"PutStepCommits":       {steprecord.CodeWriter, daemonOnly},
		"PutPlan":              {steprecord.CodeWriter, daemonOnly},
		"PutAttestation":       {steprecord.CodeWriter, daemonOnly},
		"PutRoleHolders":       {"ROLE_HOLDER_FORBIDDEN", daemonOnly},
		"PutForceStartState":   {"ROLE_HOLDER_FORBIDDEN", daemonOnly},
		"PutProjectController": {"ROLE_HOLDER_FORBIDDEN", fmt.Sprintf("only %s's daemon or a person may clear %s's controller, and %s is neither", rigP, rigP, other.session)},
		"ReplyOnAsk":           {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyInThread":        {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyToMessage":       {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyToComment":       {"ACTOR_SESSION_MISMATCH", notItsSession},
		"WriteHandoff": {"HANDOFF_FORBIDDEN", fmt.Sprintf("only the Legion daemon of the issue's own project, on its own broker token, writes a step's handoff naming its step_session (%s), and %s is not it",
			dispatch.DaemonSession(rigP), other.session)},
		// The outage route is a /api/v2 project route, where a token of another project is refused
		// by its scope before the route reads whether the caller is the project's proven daemon.
		"OutageJoin": {"PROJECT_SCOPE", fmt.Sprintf("%s's outage route takes a token of %s alone, and %s's names %s", rigP, rigP, other.session, rigQ)},
		"OutageEnd":  {"PROJECT_SCOPE", fmt.Sprintf("%s's outage route takes a token of %s alone, and %s's names %s", rigP, rigP, other.session, rigQ)},
	}
	for _, write := range withQ {
		if write.read {
			continue
		}
		var addressed []proxyRecord
		for _, record := range write.mutations() {
			if r.namesP(record) {
				addressed = append(addressed, record)
			}
		}
		if strings.HasPrefix(write.write, "the session's own conversation file") {
			for _, record := range write.records {
				if r.namesP(record) {
					t.Errorf("the control's %s through %s addressed %s %s", write.write, write.client, record.Method, record.Route)
				}
			}
			continue
		}
		// A refused row is held to its refusal on every write it sent, whether or not its route
		// names an issue: a reply to a delivery names the message or the comment by its id alone.
		if want, refused := refusedRows[write.write]; refused && write.client == "the daemon's client" {
			mutations := write.mutations()
			if len(mutations) == 0 {
				t.Errorf("the control's %s through %s sent no write (%s; the proxy recorded %+v), want it refused 403 %s, since %s", write.write, write.client, write.outcome, write.records, want.code, want.rule)
			}
			for _, record := range mutations {
				if record.Status != http.StatusForbidden || record.Code != want.code {
					t.Errorf("the control's %s through %s: %s %s was answered %d %s, want 403 %s, since %s", write.write, write.client, record.Method, record.Route, record.Status, record.Code, want.code, want.rule)
				}
			}
			continue
		}
		if len(addressed) == 0 {
			t.Errorf("the control's %s through %s wrote nothing that names %s (%s; the proxy recorded %+v), want a write on %s's objects", write.write, write.client, rigP, write.outcome, write.records, rigP)
			continue
		}
		bad := !write.ok
		for _, record := range addressed {
			bad = bad || record.Status/100 != 2
		}
		if bad {
			t.Errorf("the control's %s through %s = %s; the proxy recorded %+v; want each of its writes on %s's objects accepted 2xx, as a credential that names no project writes them", write.write, write.client, write.outcome, write.records, rigP)
		}
	}
	if len(scoped.records) != 1 || scoped.records[0].Status != http.StatusForbidden || scoped.records[0].Code != "SESSION_SCOPE" {
		t.Errorf("a token of the session %s uploading to the conversation of %s = %s, the proxy recorded %+v; want 403 SESSION_SCOPE", other.session, role.session, scoped.outcome, scoped.records)
	}
}

// roomScope sends the room its token message on connection, as a Hocuspocus provider sends it once
// its socket opens (docstest's Peer.Authenticate): the room's name, the auth kind, the token
// sub-kind and version, the schema version the socket was opened at, which is the token the
// document room reads. It then reads frames until the room's answer, passing over the sync and
// awareness frames the room may send first, and answers the scope that answer grants. The write
// and every read end at ctx's deadline.
//
// The frame is the one a document socket carries, as docs/docstest's Peer and sjawhar/ygo's
// provider/websocket write it: the document's name, the message kind, and, for an auth message,
// its sub-kind and one string, the client's token or the room's answer to it. The message kinds
// are the size driver's page's (plan_task_size_page_test.go): hocuspocusAuth, hocuspocusToken,
// hocuspocusPermissionDenied and hocuspocusAuthenticated.
func roomScope(ctx context.Context, connection *websocket.Conn, room, version string) (string, error) {
	deadline, _ := ctx.Deadline()
	if err := connection.SetWriteDeadline(deadline); err != nil {
		return "", err
	}
	if err := connection.SetReadDeadline(deadline); err != nil {
		return "", err
	}
	message := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(room)
		e.WriteVarUint(hocuspocusAuth)
		e.WriteVarUint(hocuspocusToken)
		e.WriteVarString(version)
	})
	if err := connection.WriteMessage(websocket.BinaryMessage, message); err != nil {
		return "", fmt.Errorf("send the token message: %w", err)
	}
	for {
		_, frame, err := connection.ReadMessage()
		if err != nil {
			return "", fmt.Errorf("the room sent no answer to the token message: %w", err)
		}
		decoder := encoding.NewDecoder(frame)
		if _, err := decoder.ReadVarString(); err != nil { // the document's name
			continue
		}
		if kind, err := decoder.ReadVarUint(); err != nil || kind != hocuspocusAuth {
			continue
		}
		answer, err := decoder.ReadVarUint()
		text := ""
		if err == nil {
			text, err = decoder.ReadVarString()
		}
		switch {
		case err != nil:
			return "", fmt.Errorf("the room's auth answer %x does not parse", frame)
		case answer == hocuspocusAuthenticated:
			return text, nil
		case answer == hocuspocusPermissionDenied:
			return "", fmt.Errorf("the room refused the token message: %s", text)
		}
	}
}

// headerTap is a RoundTripper that sends nothing: it keeps the headers of the request it is handed
// and answers 204 with no body. Under a token transport it yields the headers that transport puts
// on a request while the request reaches no one, so the proof among them is unspent.
type headerTap struct{ header http.Header }

func (h *headerTap) RoundTrip(request *http.Request) (*http.Response, error) {
	h.header = request.Header.Clone()
	return &http.Response{
		Status: "204 No Content", StatusCode: http.StatusNoContent, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: http.NoBody, Request: request,
	}, nil
}

// presentedBy is client's token as the daemon's Dispatch client presents it: for an upgrade to
// target, the Authorization and DPoP headers that the transport the client sends through
// (cipherclient.NewTokenTransport, as dispatchCredential builds it) puts on GET target, read off a
// headerTap in place of the network. The proof names the upgrade's own method and URL, and each
// call signs a fresh one, since Dispatch spends the proof of a request it admits.
func (r *dispatchBrokerRig) presentedBy(client *cipherclient.Client) func(target string) http.Header {
	tap := &headerTap{}
	transport := cipherclient.NewTokenTransport(client, tap)
	return func(target string) http.Header {
		r.t.Helper()
		request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
		if err != nil {
			r.t.Fatal(err)
		}
		response, err := transport.RoundTrip(request)
		if err != nil {
			r.t.Fatalf("the daemon's token transport on GET %s: %v", target, err)
		}
		_ = response.Body.Close()
		presented := http.Header{}
		presented.Set("Authorization", tap.header.Get("Authorization"))
		presented.Set("DPoP", tap.header.Get("DPoP"))
		return presented
	}
}

// docSocketAnswer is what one upgrade at a document's socket was answered: the credential it
// carried, by name, and what that credential presented, naming no token; the answer's status and
// the process its X-Dispatch-Process named; for a refusal, its Content-Type and body; and for a
// socket that opened, the scope the room granted its token message, or why it granted none.
type docSocketAnswer struct {
	credential, presented string
	status                int
	process               string
	contentType, body     string
	scope                 string
	scopeErr              error
}

func (a docSocketAnswer) String() string {
	line := fmt.Sprintf("%d %s, X-Dispatch-Process %q", a.status, http.StatusText(a.status), a.process)
	switch {
	case a.status != http.StatusSwitchingProtocols:
		return fmt.Sprintf("%s, Content-Type %q, body %q", line, a.contentType, a.body)
	case a.scopeErr != nil:
		return fmt.Sprintf("%s, and no scope: %v", line, a.scopeErr)
	}
	return fmt.Sprintf("%s, the room's scope %q", line, a.scope)
}

// openDocument upgrades to room's socket through the proxy, at schema_version version, with the
// headers credential puts on that upgrade, and answers and logs what it was answered. A socket that
// opens sends the room its token message and reads the scope the room grants (roomScope), then
// closes. The upgrade and the socket end at the test binary's deadline less testwait's margin.
func (r *dispatchBrokerRig) openDocument(name string, credential func(target string) http.Header, room, version string) docSocketAnswer {
	t := r.t
	t.Helper()
	target := r.url + "/ws/doc/" + room + "?schema_version=" + url.QueryEscape(version)
	headers := credential(target)
	answer := docSocketAnswer{credential: name, presented: "no credential"}
	if scheme, _, _ := strings.Cut(headers.Get("Authorization"), " "); scheme != "" {
		answer.presented = "Authorization " + scheme
		if headers.Get("DPoP") != "" {
			answer.presented += " beside a DPoP proof"
		}
	}
	ctx := testwait.Context(t)
	connection, response, err := (&websocket.Dialer{}).DialContext(ctx, "ws"+strings.TrimPrefix(target, "http"), headers)
	if response == nil {
		t.Fatalf("%s: the upgrade at %s got no answer: %v", name, target, err)
	}
	answer.status = response.StatusCode
	answer.process, answer.contentType = response.Header.Get("X-Dispatch-Process"), response.Header.Get("Content-Type")
	if connection != nil {
		answer.scope, answer.scopeErr = roomScope(ctx, connection, room, version)
		_ = connection.Close()
	} else {
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("%s: read the answer to the upgrade at %s: %v", name, target, err)
		}
		answer.body = strings.TrimSpace(string(body))
	}
	t.Logf("%s, presenting %s, at GET /ws/doc/%s?schema_version=%s: %s", name, answer.presented, room, version, answer)
	return answer
}

// TestARoleOpensADocumentWithItsOwnToken runs against the real Dispatch through the proxy
// DISPATCH_PROOF_ORIGINS names: the document socket GET /ws/doc/<room> admits a broker-issued token
// with its DPoP proof, opens it read-only, since a token's connection writes nothing and a program
// writes a document through POST /api/v1/artifacts/{id}/edits, and refuses the shared bearer and a
// request with no credential before the upgrade, as JSON naming its process. Each token's upgrade
// carries what the daemon's own Dispatch client puts on GET <proxy>/ws/doc/<room>: the
// Authorization and DPoP headers of its token transport (presentedBy), so each proof is fresh and
// names the upgrade's own method and URL. The room is socket-notes.md, a document the rig's setup
// adds to the daemon's issue of P. The upgrade's schema_version and the token message both carry
// the version GET /api/v1/schema/blocks answers, the schema this server serves, so the fleet would
// admit a person's page writable. Once a socket opens, the test sends the room its token message
// and reads the scope the room grants.
//
// The rows, in order, and why each is there:
//   - The daemon's token of P: 101, X-Dispatch-Process and the scope readonly. It is the
//     admission itself, and the control of every row after it: the 101 names the process.
//   - OtherProjectAccount's daemon token, of Q, on the same document: 101 and readonly. P is a
//     public project, which the rig makes no other, so the token of another project sees the
//     document and opens its socket, read-only as every token's is.
//   - The shared bearer alone: 401 DOC_SOCKET_CREDENTIAL_REFUSED as JSON, naming the process the
//     101 named. The door the shared bearer once opened stays shut, and says why.
//   - No credential: 401 NO_IDENTITY as JSON, naming the same process.
//
// Each answer is logged and written to the table before any row is judged. The first row fails
// with Fatalf, since every later row is read against it: on a server whose document socket takes
// the sign-in cookie alone, the run stops there, at that server's plain-text 401 "unauthorized".
func TestARoleOpensADocumentWithItsOwnToken(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
	const document = "socket-notes.md"
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.call(http.MethodPost, "/api/v1/issues/"+r.pDaemon+"/artifacts", false, map[string]any{
		"name": document, "actor": rigSetupActor,
		"content": "Notes of the daemon of " + rigP + ", whose socket it opens with its own token.\n",
	}, http.StatusCreated, &created)
	room := created.Artifact.ID
	if room == "" {
		t.Fatalf("Dispatch created %s on %s with no id", document, r.pDaemon)
	}
	var schema struct {
		Version *int `json:"version"`
	}
	r.call(http.MethodGet, "/api/v1/schema/blocks", false, nil, http.StatusOK, &schema)
	if schema.Version == nil {
		t.Fatal("GET /api/v1/schema/blocks answered no version")
	}
	version := strconv.Itoa(*schema.Version)

	subject, _ := r.daemonSubject()
	own := r.openDocument("the daemon's token of "+rigP, r.presentedBy(r.daemonTokenClient(subject)), room, version)
	other := r.openDocument("OtherProjectAccount's daemon token, of "+rigQ, r.presentedBy(r.otherProjectBrokerClient()), room, version)
	shared := r.openDocument("the shared bearer alone", func(string) http.Header {
		return http.Header{"Authorization": {"Bearer " + r.dispatch.token}}
	}, room, version)
	none := r.openDocument("no credential", func(string) http.Header { return http.Header{} }, room, version)

	report := r.report("c-ds-e2e: a role opens a document with its own token")
	report.say("Each upgrade is GET /ws/doc/%s?schema_version=%s through the proxy %s, which DISPATCH_PROOF_ORIGINS names: the room of %s, a document of %s on the daemon's issue %s, at the schema version GET /api/v1/schema/blocks answers.",
		room, version, r.url, document, rigP, r.pDaemon)
	for _, answer := range []docSocketAnswer{own, other, shared, none} {
		report.say("%s, presenting %s: %s.", answer.credential, answer.presented, answer)
	}
	report.write("doc-socket")

	if own.status != http.StatusSwitchingProtocols || own.process == "" || own.scopeErr != nil || own.scope != "readonly" {
		t.Fatalf("%s on %s, a document of %s, was answered %s; want 101 naming its process in X-Dispatch-Process, and the room's scope readonly, since a token's connection writes nothing",
			own.credential, document, rigP, own)
	}
	if other.status != http.StatusSwitchingProtocols || other.scopeErr != nil || other.scope != "readonly" {
		t.Errorf("%s on %s, a document of the public project %s, was answered %s; want 101 and the room's scope readonly, since a token's connection writes nothing",
			other.credential, document, rigP, other)
	}
	for _, refused := range []struct {
		answer docSocketAnswer
		code   string
	}{{shared, "DOC_SOCKET_CREDENTIAL_REFUSED"}, {none, "NO_IDENTITY"}} {
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(refused.answer.body), &refusal); err != nil || refused.answer.status != http.StatusUnauthorized || refusal.Code != refused.code {
			t.Errorf("%s was answered %s; want 401 %s as JSON", refused.answer.credential, refused.answer, refused.code)
		}
		if refused.answer.process != own.process {
			t.Errorf("the refusal of %s names the process %q in X-Dispatch-Process, want %q, the one the 101 named", refused.answer.credential, refused.answer.process, own.process)
		}
	}
}

// proxyLifetime is how long an access token of C2's broker lives: L in C2's bound.
const proxyLifetime = 420 * time.Second

// proxyTradeBound is the most trades a run of wall time T may make, one for the first token and one
// for each half life after it: 1 + T / (L / 2 - proxyHalfLifeSlack). The proxy's one client trades
// again once half of the life a token had when it landed has passed (renewalAt of
// packages/cipher-client/src/token-client.ts), about 210 s after a 420 s token landed. C2 wrote its
// bound, 1 + T / (L - 300 s), for the renewal 300 s before a token's expiry that INFRA-7414
// replaced with the half life; for a token longer than 600 s a client that renews at its half life
// trades more often than that, so the check holds the proxy to the half life's bound instead.
func proxyTradeBound(wall time.Duration) float64 {
	return 1 + wall.Seconds()/(proxyLifetime/2-proxyHalfLifeSlack).Seconds()
}

// proxyHalfLifeSlack is how far before a token's half life, reckoned from the expiry the broker's
// introspection names, C2 lets the proxy renew it. The broker writes that expiry and the
// answer's expires_in in whole seconds, truncated (EXPIRES_IN_STEP_MS of
// packages/cipher-client/src/token-client.ts), so the life the client reckons from expires_in
// can be up to a second short, and the half life it renews at up to half a second early.
const proxyHalfLifeSlack = time.Second / 2

// proxyReads is how long C2's client reads, from its own start: longer than two renewal periods of
// a 420 s token, 420 s, with 60 s to spare. The proxy renews a token at its half life, 210 s after
// it landed, so the run presents the token the proxy traded first and the two it renewed with,
// and makes no third renewal: that comes at the third token's half life, near 630 s.
const proxyReads = 480 * time.Second

// proxyPace is the least time between the starts of two requests of C2's client: in proxyReads
// it sends at most 4,801, so it makes the 2,000 C2 asks for while the proxy and Dispatch answer
// each request within 240 ms.
const proxyPace = 100 * time.Millisecond

// proxyExitPattern is the last line `dispatch proxy` writes on standard error (proxyExitLine in
// packages/envoy-client/src/dispatch-proxy-command.ts): the requests it sent to Dispatch, the
// trades that gave it a token, and those of them that followed a BROKER_TOKEN_NOT_ACTIVE answer.
var proxyExitPattern = regexp.MustCompile(`^dispatch proxy: (\d+) requests, (\d+) trades, (\d+) after BROKER_TOKEN_NOT_ACTIVE$`)

// proxyClient is the tool C2 runs under `dispatch proxy`: a Python script of the standard library
// alone, as INFRA-4430's tools are, whose one connection is the proxy's unix socket. It reads its
// orders from input.json beside it and writes what it was answered to output.json beside it
// (proxyClientRun). The routes and bodies are Dispatch's own: GET /api/v1/issues pages with limit
// and offset and answers {issues, total, limit, offset} (issue_page.go, parseIssuePage); GET
// /api/v1/issues/{key}/events pages with after and limit and answers an array of events, each
// with its seq (events.go, parseEventListOptions); GET /api/v1/artifacts/{id}/versions/{number}
// answers a file's version as its bytes (artifacts.go, getArtifactVersion); and POST
// /api/v1/issues/{key}/comments takes {body}, whose actor the session a broker token proves
// decides (server.go, bearerSessionActor), and answers a repeat under its Idempotency-Key with the
// first answer and Idempotency-Replayed: ?1 (request_keys.go).
const proxyClient = `# The tool run of TestTheProxyServesAToolRunWithOneTradeForEachRenewal
# (packages/daemon/internal/daemon/dispatch_broker_live_test.go), the command dispatch proxy runs.
# It holds no credential and imports nothing past Python's standard library: its one connection
# is an http.client.HTTPConnection whose connect opens an AF_UNIX socket at DISPATCH_PROXY_SOCKET,
# as dispatch proxy --help shows a tool doing.
#
# It reads its orders from input.json beside it and writes what it was answered to output.json
# beside it. In order: one read of a file's version 1, whose bytes it hashes; one comment POST,
# sent twice under one Idempotency-Key; then pages of GET /api/v1/issues?project=<project> and of
# GET /api/v1/issues/<key>/events for each issue those pages list, over and over, until the
# orders' seconds have passed since its start. It starts at most one request each pace seconds.
# A request the socket fails is written with status 0 and its error, and is not sent again.
import hashlib
import http.client
import json
import os
import socket
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))


class ProxyConnection(http.client.HTTPConnection):
    """A connection to the proxy's unix socket. The host it names is not read: the proxy sends
    each request to the Dispatch server a dispatch command resolves."""

    def __init__(self):
        super().__init__("dispatch", timeout=120)

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(os.environ["DISPATCH_PROXY_SOCKET"])


def main():
    with open(os.path.join(HERE, "input.json")) as orders_file:
        orders = json.load(orders_file)
    connection = ProxyConnection()
    started = time.monotonic()
    deadline = started + orders["seconds"]
    out = {"answers": [], "version": None, "comments": [], "error": None}

    def send(method, path, body=None, headers=None):
        """Sends one request in its turn, and answers its status, its answer and its body."""
        wait = started + len(out["answers"]) * orders["pace"] - time.monotonic()
        if wait > 0:
            time.sleep(wait)
        try:
            connection.request(method, path, body=body, headers=headers or {})
            answer = connection.getresponse()
            data = answer.read()
        except (OSError, http.client.HTTPException) as error:
            connection.close()
            out["answers"].append({"method": method, "path": path, "status": 0, "error": repr(error)})
            return 0, None, b""
        out["answers"].append({"method": method, "path": path, "status": answer.status})
        return answer.status, answer, data

    try:
        status, answer, data = send("GET", "/api/v1/artifacts/%s/versions/1" % orders["artifact"])
        out["version"] = {
            "status": status,
            "bytes": len(data),
            "sha256": hashlib.sha256(data).hexdigest(),
            "content_type": answer.getheader("Content-Type") if answer else None,
        }
        comment = json.dumps({"body": orders["comment"]}).encode()
        for _ in range(2):
            status, answer, data = send(
                "POST",
                "/api/v1/issues/%s/comments" % orders["issue"],
                body=comment,
                headers={"Content-Type": "application/json", "Idempotency-Key": orders["key"]},
            )
            out["comments"].append({
                "status": status,
                "replayed": answer.getheader("Idempotency-Replayed") if answer else None,
                "id": json.loads(data).get("id") if status == 201 else None,
            })
        while time.monotonic() < deadline:
            keys = []
            offset = 0
            while time.monotonic() < deadline:
                status, _, data = send(
                    "GET",
                    "/api/v1/issues?project=%s&limit=%d&offset=%d" % (orders["project"], orders["issue_page"], offset),
                )
                if status != 200:
                    break
                page = json.loads(data)
                keys.extend(issue["key"] for issue in page["issues"])
                offset += len(page["issues"])
                if not page["issues"] or offset >= page["total"]:
                    break
            for key in keys:
                after = 0
                while time.monotonic() < deadline:
                    status, _, data = send(
                        "GET", "/api/v1/issues/%s/events?after=%d&limit=%d" % (key, after, orders["event_page"])
                    )
                    if status != 200:
                        break
                    events = json.loads(data)
                    if events:
                        after = events[-1]["seq"]
                    if len(events) < orders["event_page"]:
                        break
    except Exception as error:
        out["error"] = repr(error)
    out["seconds"] = time.monotonic() - started
    with open(os.path.join(HERE, "output.json"), "w") as written:
        json.dump(out, written)
    return 1 if out["error"] else 0


if __name__ == "__main__":
    sys.exit(main())
`

// proxyClientRun is what proxyClient wrote to output.json: each request it sent with the status
// it was answered (0, with the error, for one the socket failed), the file's version it read, its
// two comment POSTs, how long it ran, and the exception that ended it early, if one did.
type proxyClientRun struct {
	Answers []struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Status int    `json:"status"`
		Error  string `json:"error"`
	} `json:"answers"`
	Version struct {
		Status      int    `json:"status"`
		Bytes       int    `json:"bytes"`
		SHA256      string `json:"sha256"`
		ContentType string `json:"content_type"`
	} `json:"version"`
	Comments []struct {
		Status   int    `json:"status"`
		Replayed string `json:"replayed"`
		ID       string `json:"id"`
	} `json:"comments"`
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error"`
}

// TestTheProxyServesAToolRunWithOneTradeForEachRenewal is dispatch://INFRA-4799's C2. With the
// broker's access tokens living 420 s, `dispatch proxy` runs in a role's environment of P with
// proxyClient as its command, which reaches Dispatch through the proxy's unix socket alone. The
// client reads back 64 KiB of random bytes the role uploaded to P's issue as a file, at GET
// /api/v1/artifacts/<id>/versions/1; posts one comment on that issue twice under one
// Idempotency-Key; and for 480 s, longer than two renewal periods of a token of that lifetime,
// 420 s, since the proxy renews a token at its half life, reads pages of P's issues and of each
// issue's events, the reads INFRA-4430's work-cost makes, starting one request each 100 ms at
// most. Each token the run presents is read back at the broker's introspection when it is first
// presented, while it is live (commandIntrospecting). The result is a table: T, the proxy run's
// wall time; L, the lifetime; the proxy's exit line; the client's requests and their answers; the
// requests the recording proxy holds of the role's session from the mark on; and each token
// presented from the mark on, by its digest, with its session, when it was first and last
// presented and when it expired. It prints no token.
//
// Controls: the run exits 0; every read answers 200 and the client makes at least 2,000
// requests; the bytes read back hash as the bytes uploaded; both comment POSTs answer 201, the
// second replayed (Idempotency-Replayed: ?1), and the issue holds the comment once; the run
// outlives two renewal periods of the first token, T > L; the distinct tokens the role's session
// presented from the mark on, m′, are exactly 3 and at most 1 + T / (L / 2 - 0.5 s), so the proxy
// traded for its first token and once for each of its two renewals, and never once for each
// request; each token after the first was first presented no earlier than the half life of the
// token before it, that token's expiry less L / 2 (less proxyHalfLifeSlack), and before that
// token's expiry, so the proxy renewed each of the first two tokens at its half life; each token
// was presented only before its own expiry; and the exit line's m is m′, its n the requests the
// recording proxy holds of that session from the mark on, and its r 0. The same proxy in the
// role's environment without dispatch_token_broker, where DISPATCH_TOKEN_FILE stands in place of
// DISPATCH_TOKEN_BROKER, exits 2 naming DISPATCH_TOKEN_BROKER, runs no command (touch <marker>),
// and sends Dispatch nothing.
//
// It takes about nine minutes past the rig's start, so it runs only when LEGION_E2E_PROXY=1.
//
//nolint:paralleltest // it holds each renewal to the half life of a 420 s token (proxyLifetime, within proxyHalfLifeSlack) and the run's trades to proxyTradeBound, wall-clock bounds the load of a rig beside it could push past.
func TestTheProxyServesAToolRunWithOneTradeForEachRenewal(t *testing.T) {
	if os.Getenv("LEGION_E2E_PROXY") != "1" {
		t.Skip("LEGION_E2E_PROXY is not 1: this check reads through the proxy for 480 s, past two renewals of a 420 s token, each at its half life, about nine minutes in all, so it runs only when that variable asks for it")
	}
	r := newDispatchBrokerRig(t, proxyLifetime)
	python, err := hosttool.Path("python3")
	if err != nil {
		t.Fatalf("the proxy runs the client under python3: %v", err)
	}
	role := r.registeredRole("proxy")
	env := r.environment(role, "")
	// The pages the client reads: P's two issues and 30 more, so a listing of P takes four pages.
	// Their titles are alike on purpose, so each create is forced past Dispatch's near-copy gate
	// (409 POSSIBLE_DUPLICATE otherwise).
	for i := range 30 {
		r.call(http.MethodPost, "/api/v1/issues", false, map[string]any{
			"project": rigP, "title": fmt.Sprintf("Issue %d of the pages the proxy's client reads", i+1),
			"actor": rigSetupActor, "force": true,
		}, http.StatusCreated, nil)
	}

	// The file the client reads back: 64 KiB of random bytes the role uploads itself, stored as
	// its bytes, since its name does not end in .md.
	uploaded := make([]byte, 64<<10)
	if _, err := rand.Read(uploaded); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(r.dir, "rig-proxy.bin")
	if err := os.WriteFile(file, uploaded, 0o600); err != nil {
		t.Fatal(err)
	}
	if upload := r.command(role, env, "artifact", "--issue", r.pIssue, "--name", "rig-proxy.bin", "--path", file); upload.code != 0 {
		t.Fatalf("dispatch artifact of rig-proxy.bin in the role's environment = %s, want the file uploaded", upload.outcome())
	}
	artifact := r.artifacts(r.pIssue)["rig-proxy.bin"]
	if artifact == "" {
		t.Fatalf("%s holds no artifact named rig-proxy.bin after its upload", r.pIssue)
	}
	sum := sha256.Sum256(uploaded)
	uploadedSHA := hex.EncodeToString(sum[:])

	// The client and its orders, in a directory of their own, where it writes what it was answered.
	clientDir := filepath.Join(r.dir, "proxy-client")
	if err := os.MkdirAll(clientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	client := filepath.Join(clientDir, "client.py")
	if err := os.WriteFile(client, []byte(proxyClient), 0o600); err != nil {
		t.Fatal(err)
	}
	key := "rig-proxy-" + uuid.NewString()
	comment := "The proxy run's one comment, posted twice under the Idempotency-Key " + key + "."
	orders, err := json.Marshal(map[string]any{
		"project": rigP, "issue": r.pIssue, "artifact": artifact, "comment": comment, "key": key,
		"seconds": proxyReads.Seconds(), "pace": proxyPace.Seconds(), "issue_page": 10, "event_page": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clientDir, "input.json"), orders, 0o600); err != nil {
		t.Fatal(err)
	}

	mark := r.proxy.count()
	start := time.Now()
	// The client reads for proxyReads, longer than the default span.
	run := r.commandIntrospecting(mark, testwait.Span(proxyReads+testwait.DefaultSpan), role, env, "proxy", "--socket", testtmp.Socket(t, "d.sock"), "--", python, client)
	wall := time.Since(start)
	after := r.proxy.since(t, mark)

	var got proxyClientRun
	if written, err := os.ReadFile(filepath.Join(clientDir, "output.json")); err != nil {
		t.Errorf("the client wrote no output.json (%v); the proxy run = %s", err, run.outcome())
	} else if err := json.Unmarshal(written, &got); err != nil {
		t.Errorf("decode the client's output.json: %v", err)
	}

	// Each token presented from the mark on, in the order it was first presented, as the broker's
	// introspection answered it when the token was first presented, while it was live
	// (commandIntrospecting): the run outlives L, so the first token has expired by now.
	// sessionTokens are those of the role's session, whose requests are the ones they carried.
	var tokens, sessionTokens []string
	presented := map[string][]proxyRecord{}
	for _, record := range after {
		if record.Scheme != "DPoP" {
			continue
		}
		if presented[record.Token] == nil {
			tokens = append(tokens, record.Token)
		}
		presented[record.Token] = append(presented[record.Token], record)
	}
	requestsOfSession := 0
	for _, digest := range tokens {
		if r.introspect(digest).Session == role.session {
			sessionTokens = append(sessionTokens, digest)
			requestsOfSession += len(presented[digest])
		}
	}
	bound := proxyTradeBound(wall)

	stderrLines := strings.Split(strings.TrimRight(run.stderr, "\n"), "\n")
	exitLine := stderrLines[len(stderrLines)-1]
	exit := proxyExitPattern.FindStringSubmatch(exitLine)
	var requests, trades, renewed int
	if exit != nil {
		requests, _ = strconv.Atoi(exit[1])
		trades, _ = strconv.Atoi(exit[2])
		renewed, _ = strconv.Atoi(exit[3])
	}

	reads := 0
	var unread []string
	for _, answer := range got.Answers {
		if answer.Method != http.MethodGet {
			continue
		}
		reads++
		if answer.Status != http.StatusOK {
			unread = append(unread, strings.TrimSpace(fmt.Sprintf("GET %s = %d %s", answer.Path, answer.Status, answer.Error)))
		}
	}
	posts := make([]string, len(got.Comments))
	for i, post := range got.Comments {
		replayed := post.Replayed
		if replayed == "" {
			replayed = "absent"
		}
		posts[i] = fmt.Sprintf("%d with Idempotency-Replayed %s, comment %s", post.Status, replayed, post.ID)
	}
	var onIssue []struct {
		Body string `json:"body"`
	}
	r.call(http.MethodGet, "/api/v1/issues/"+r.pIssue+"/comments", false, nil, http.StatusOK, &onIssue)
	held := 0
	for _, each := range onIssue {
		if strings.TrimSpace(each.Body) == comment {
			held++
		}
	}

	// The control: the same proxy in the role's environment without the setting, with a command
	// that leaves a marker behind if it runs at all.
	shared := r.file("dispatch-shared-token", r.dispatch.token)
	marker := filepath.Join(r.dir, "proxy-control-ran")
	controlMark := r.proxy.count()
	control := r.command(role, r.environment(role, shared), "proxy", "--socket", testtmp.Socket(t, "d.sock"), "--", "touch", marker)
	controlRecords := r.proxy.since(t, controlMark)
	_, markerErr := os.Stat(marker)
	controlRan := !errors.Is(markerErr, os.ErrNotExist)

	report := r.report("C2: a tool run's reads through dispatch proxy, with one trade for each renewal")
	report.say("`dispatch proxy` ran in the environment of the role %s, a registered session of an ExchangeRolesAccount pod of %s, with `python3 %s` as its command (proxyClient): a Python standard-library client that reaches Dispatch over the proxy's unix socket alone. The broker's access tokens live %.0f s. The proxy's one client trades again once half a token's life has passed, about %.0f s after it landed. The client read back rig-proxy.bin, a file of %d random bytes the role uploaded to %s, posted one comment on %s twice under one Idempotency-Key, and for %.0f s read pages of %s's issues and of each issue's events, starting one request each %d ms at most.",
		role.session, rigP, client, proxyLifetime.Seconds(), (proxyLifetime / 2).Seconds(), len(uploaded), r.pIssue, r.pIssue, proxyReads.Seconds(), rigP, proxyPace.Milliseconds())
	exitCell := exitLine
	if exit == nil {
		exitCell = "none: the last line on standard error is " + strconv.Quote(exitLine)
	}
	stopped := got.Error
	if stopped == "" {
		stopped = "none"
	}
	report.table("The run", []string{"quantity", "value"}, [][]string{
		{"T, the proxy run's wall time", fmt.Sprintf("%.1f s", wall.Seconds())},
		{"L, an access token's lifetime", fmt.Sprintf("%.0f s", proxyLifetime.Seconds())},
		{"1 + T / (L / 2 - 0.5 s), the most trades the run may make", fmt.Sprintf("%.2f", bound)},
		{"the proxy's exit status", strconv.Itoa(run.code)},
		{"the proxy's exit line", exitCell},
		{"the client's requests", fmt.Sprintf("%d in %.1f s: %d reads, %d of them answered 200, and %d comment POSTs", len(got.Answers), got.Seconds, reads, reads-len(unread), len(got.Comments))},
		{"the exception that stopped the client", stopped},
		{"the recording proxy's requests from the mark on", fmt.Sprintf("%d, %d of them of the session %s", len(after), requestsOfSession, role.session)},
		{"m′, the distinct tokens that session presented from the mark on", strconv.Itoa(len(sessionTokens))},
		{"the file's version 1", fmt.Sprintf("%d, %d bytes of %s with SHA-256 %s; the upload's SHA-256 %s", got.Version.Status, got.Version.Bytes, got.Version.ContentType, got.Version.SHA256, uploadedSHA)},
		{"the comment POSTs", strings.Join(posts, "; ")},
		{"the comments on " + r.pIssue + " with the client's body", strconv.Itoa(held)},
	})
	var tokenRows [][]string
	for _, digest := range tokens {
		token, records := r.tokens[digest], presented[digest]
		expiry := "none named"
		if at := token.expiry(); !at.IsZero() {
			expiry = fmt.Sprintf("%s (%.1f s)", at.UTC().Format(time.RFC3339), at.Sub(start).Seconds())
		}
		tokenRows = append(tokenRows, []string{
			digest, token.Session, strconv.FormatBool(token.Active),
			fmt.Sprintf("%.1f s", records[0].At.Sub(start).Seconds()), fmt.Sprintf("%.1f s", records[len(records)-1].At.Sub(start).Seconds()),
			strconv.Itoa(len(records)), expiry,
		})
	}
	report.table("Each token presented from the mark on, its times in seconds after the proxy run started",
		[]string{"token (digest)", "session", "active when first presented", "first presented", "last presented", "requests", "expiry"}, tokenRows)
	report.say("The proxy run printed (%s):", run.outcome())
	report.quote(run.stdout + run.stderr)
	markerState := "was not made"
	if controlRan {
		markerState = "exists"
	}
	report.say("The control: the same `dispatch proxy` in the role's environment without the setting, DISPATCH_TOKEN_FILE in place of DISPATCH_TOKEN_BROKER, with `touch %s` as its command. It exited %d; the marker %s; the recording proxy holds %d requests from its mark. It printed:", marker, control.code, markerState, len(controlRecords))
	report.quote(control.stdout + control.stderr)
	report.write("c2")

	if run.code != 0 {
		t.Errorf("dispatch proxy with the client = %s, want exit 0, the client's own status", run.outcome())
	}
	if got.Error != "" {
		t.Errorf("the client stopped early: %s", got.Error)
	}
	if len(got.Answers) < 2000 {
		t.Errorf("the client made %d requests in %.1f s, want at least 2,000", len(got.Answers), got.Seconds)
	}
	if wall <= proxyLifetime {
		t.Errorf("the proxy run took %s, want more than %s, two renewal periods of the token the proxy traded first, each half its life", wall, proxyLifetime)
	}
	if reads == 0 || len(unread) > 0 {
		t.Errorf("%d of the client's %d reads were not answered 200, want every one answered 200; the first: %s", len(unread), reads, strings.Join(unread[:min(5, len(unread))], "; "))
	}
	if got.Version.Status != http.StatusOK || got.Version.SHA256 != uploadedSHA {
		t.Errorf("the client's read of version 1 of rig-proxy.bin = %d, %d bytes with SHA-256 %s; want 200 and the %d bytes uploaded, SHA-256 %s", got.Version.Status, got.Version.Bytes, got.Version.SHA256, len(uploaded), uploadedSHA)
	}
	if len(got.Comments) != 2 || got.Comments[0].Status != http.StatusCreated || got.Comments[0].Replayed != "" ||
		got.Comments[1].Status != http.StatusCreated || got.Comments[1].Replayed != "?1" {
		t.Errorf("the client's two comment POSTs under one Idempotency-Key = %s; want 201, then 201 with Idempotency-Replayed: ?1", strings.Join(posts, "; "))
	}
	if held != 1 {
		t.Errorf("%s holds %d comments with the body the client posted, want exactly 1", r.pIssue, held)
	}
	if len(sessionTokens) != 3 {
		t.Errorf("the session %s presented %d distinct tokens from the mark on, want exactly 3: the token the proxy traded first and the two it renewed with, each at the half life of the token before it", role.session, len(sessionTokens))
	} else {
		for i := 1; i < len(sessionTokens); i++ {
			earlier, later := sessionTokens[i-1], sessionTokens[i]
			earlierExpiry := r.tokens[earlier].expiry()
			if earlierExpiry.IsZero() {
				continue
			}
			halfLife := earlierExpiry.Add(-proxyLifetime / 2)
			renewed := presented[later][0].At
			if renewed.Before(halfLife.Add(-proxyHalfLifeSlack)) || !renewed.Before(earlierExpiry) {
				t.Errorf("the session's token %d, %s, was first presented at %s, %.1f s after the proxy run started; want it no earlier than %s (%.1f s), the half life of token %d, %s, less %s, and before that token's expiry %s (%.1f s)",
					i+1, later, renewed.UTC().Format(time.RFC3339Nano), renewed.Sub(start).Seconds(),
					halfLife.UTC().Format(time.RFC3339), halfLife.Sub(start).Seconds(), i, earlier, proxyHalfLifeSlack,
					earlierExpiry.UTC().Format(time.RFC3339), earlierExpiry.Sub(start).Seconds())
			}
		}
	}
	// The bound of one trade for each half life (proxyTradeBound). With exactly 3 tokens and T > L the
	// bound is above 3, so this check fails only where one of the checks above fails too; it stays
	// because C2 states a bound.
	if float64(len(sessionTokens)) > bound {
		t.Errorf("the session %s presented %d distinct tokens in a run of %.1f s, want at most 1 + T / (L / 2 - 0.5 s) = %.2f", role.session, len(sessionTokens), wall.Seconds(), bound)
	}
	for _, digest := range sessionTokens {
		expiry := r.tokens[digest].expiry()
		if expiry.IsZero() {
			t.Errorf("the broker's introspection named no expiry for token %s", digest)
			continue
		}
		for _, record := range presented[digest] {
			if !record.At.Before(expiry) {
				t.Errorf("token %s was presented at %s, on %s %s, at or after its expiry %s", digest, record.At.UTC().Format(time.RFC3339Nano), record.Method, record.Route, expiry.UTC().Format(time.RFC3339))
				break
			}
		}
	}
	switch {
	case exit == nil:
		t.Errorf("the last line dispatch proxy wrote on standard error is %q, want its exit line", exitLine)
	case trades != len(sessionTokens) || requests != requestsOfSession || renewed != 0:
		t.Errorf("the exit line %q names %d requests, %d trades and %d after BROKER_TOKEN_NOT_ACTIVE; want %d requests, the recording proxy's of %s from the mark on, %d trades, the distinct tokens that session presented, and 0",
			exitLine, requests, trades, renewed, requestsOfSession, role.session, len(sessionTokens))
	}
	if control.code != 2 || !strings.Contains(control.stderr, "DISPATCH_TOKEN_BROKER") {
		t.Errorf("dispatch proxy without the setting = %s, want exit 2 naming DISPATCH_TOKEN_BROKER, the cause it cannot start for", control.outcome())
	}
	if controlRan {
		t.Errorf("dispatch proxy without the setting ran its command: %s exists (%v)", marker, markerErr)
	}
	if len(controlRecords) != 0 {
		t.Errorf("the recording proxy holds %d requests from the control's mark, want none: %+v", len(controlRecords), controlRecords)
	}
}

// The rig's proxy lands the record of a request whose answer breaks off part way through its body.
// httputil.ReverseProxy, running under an HTTP server, aborts the handler with
// http.ErrAbortHandler when it cannot copy the whole body, so a record landed only after
// forward.ServeHTTP returns never lands, its request stays in flight, and landedSince waits for
// it for good (since, to the end of its span). Dispatch whose connection drops mid-answer, or a
// client that gives up while the answer is still going out, is that case. A table must name such
// a request with what the proxy saw of it, and landedSince must return once the client's call has.
func TestTheRigsProxyLandsARecordWhoseAnswerBreaksOff(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // the connection closes with 93 bytes of the body unsent
	}))
	t.Cleanup(upstream.Close)
	proxy := newRecordingProxy()
	proxy.forward(upstream.URL)
	front := httptest.NewServer(proxy.at("proxy"))
	t.Cleanup(front.Close)

	mark := proxy.count()
	answer, err := http.Get(front.URL + "/api/v1/whoami")
	if err == nil {
		_, _ = io.Copy(io.Discard, answer.Body)
		_ = answer.Body.Close()
	}
	read := make(chan []proxyRecord, 1)
	go func() { read <- proxy.landedSince(mark) }()
	select {
	case records := <-read:
		if len(records) != 1 || records[0].Route != "/api/v1/whoami" {
			t.Fatalf("landedSince(%d) = %+v, want the one request to /api/v1/whoami", mark, records)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("landedSince(%d) still waits 10 s after the client's call returned: the record of a request whose answer broke off never lands, so every since() from that mark on waits out its span", mark)
	}
}
