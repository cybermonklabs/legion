//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"compress/gzip"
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
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rigP = ciphertest.ExchangeProject
	rigQ = ciphertest.OtherProject
)

const rigServerURL = "https://dispatch.example"

const rigUnlistedAccount = "system:serviceaccount:example-ns:not-listed"

const (
	rigPublicReaderAccount = "system:serviceaccount:example-ns:example-public-reader"
	rigPublicReaderSession = "example-public-reader"
)

const rigHiddenProject = "HIDDEN"

const (
	rigCheck  = "k4-rig"
	rigCommit = "4425f00d4425f00d4425f00d4425f00d4425f00d"
)

const rigLanes = 8

type dispatchBrokerRig struct {
	t                       *testing.T
	dir                     string
	broker                  *ciphertest.Rig
	dispatch                *scratchDispatch
	proxy                   *recordingProxy
	listener                *rigListener
	lanes                   []proxyLane
	url, outside            string
	registrar               string
	pIssue, pDaemon, qIssue string
	launch                  map[string]string
	tokens                  map[string]rigToken
	documentsOfP            map[string]bool
	direct                  *http.Client
	bun                     string
	dispatchCLI             string
	brokerClients           string
}

type rigToken ciphertest.Introspection

func (k rigToken) expiry() time.Time {
	if k.ExpiresAt == 0 {
		return time.Time{}
	}
	return time.Unix(k.ExpiresAt, 0)
}

func newDispatchBrokerRig(t *testing.T, lifetime time.Duration) *dispatchBrokerRig {
	t.Helper()
	return newDispatchBrokerRigWith(t, lifetime, (*dispatchBrokerRig).setUp)
}

type dispatchBrokerRigSettings struct {
	dispatchEnv []string
	broker      []ciphertest.Option
}

func newDispatchBrokerRigWith(t *testing.T, lifetime time.Duration, seed func(*dispatchBrokerRig)) *dispatchBrokerRig {
	t.Helper()
	return newDispatchBrokerRigOn(t, lifetime, seed, dispatchBrokerRigSettings{})
}

func newDispatchBrokerRigOn(t *testing.T, lifetime time.Duration, seed func(*dispatchBrokerRig), settings dispatchBrokerRigSettings) *dispatchBrokerRig {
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
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	var dispatchCLI, brokerClients string
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		dispatchCLI = dispatchBrokerBundle(t, "LEGION_E2E_BROKER_CLI")
		brokerClients = dispatchBrokerBundle(t, "LEGION_E2E_BROKER_CLIENTS")
	} else {
		if info, err := os.Stat(filepath.Join(root, "node_modules")); err != nil || !info.IsDir() {
			t.Fatalf("%s is missing: run `bun install` at the checkout's root (scripts/e2e/dispatch-broker.sh does)", filepath.Join(root, "node_modules"))
		}
		dispatchCLI = filepath.Join(root, "packages", "envoy-client", "bin", "dispatch.ts")
		brokerClients = filepath.Join(root, "scripts", "e2e", "dispatch-broker-clients.ts")
	}
	r := &dispatchBrokerRig{
		t: t, dir: t.TempDir(), launch: launchVariables(t), tokens: map[string]rigToken{}, listener: &rigListener{},
		direct: &http.Client{Timeout: 30 * time.Second}, bun: bun, dispatchCLI: dispatchCLI, brokerClients: brokerClients,
		lanes: newProxyLanes(t, rigLanes),
	}
	r.broker = ciphertest.NewRig(t, append([]ciphertest.Option{ciphertest.WithAccessLifetime(lifetime)}, settings.broker...)...)
	r.dispatch, r.proxy, r.url, r.outside = startBrokerDispatch(t, brokerDispatchSetup{
		root: root, brokerURL: r.broker.URL, listener: r.listener, extra: settings.dispatchEnv,
		accountTokenFile: r.file("dispatch-account-token", r.broker.UIToken), lanes: r.lanes,
	})
	r.registrar = r.file("daemon-account-token", r.broker.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour))
	r.call(http.MethodGet, "/api/v1/whoami", true, nil, http.StatusOK, nil)
	seed(r)
	t.Logf("broker %s; Dispatch %s (DISPATCH_SERVER_URL %s), reached through the proxy %s, which DISPATCH_PROOF_ORIGINS names, and %s, which it does not; issues %s and %s of %s",
		r.broker.URL, r.dispatch.base, rigServerURL, r.url, r.outside, r.pIssue, r.pDaemon, rigP)
	if r.qIssue != "" {
		t.Logf("issue %s of the other project %s", r.qIssue, rigQ)
	}
	return r
}

func dispatchBrokerBundle(t *testing.T, variable string) string {
	t.Helper()
	runfiles, relative := os.Getenv("TEST_SRCDIR"), os.Getenv(variable)
	if runfiles == "" || relative == "" {
		t.Fatalf("the broker proof requires TEST_SRCDIR and %s to locate its bundle", variable)
	}
	bundle := filepath.Join(runfiles, filepath.FromSlash(relative))
	info, err := os.Stat(bundle)
	if err != nil {
		t.Fatalf("read the %s bundle: %v", variable, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s does not name a bundle file: %s", variable, bundle)
	}
	return bundle
}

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

const rigDaemonRole = "rig-daemon-answers"

const rigReplacedSession = "rig-replaced-by-the-daemon"

type rigListener struct {
	mu       sync.Mutex
	replaced map[string]listenerwire.SessionSuccessors
}

func (l *rigListener) replace(successors listenerwire.SessionSuccessors) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.replaced == nil {
		l.replaced = map[string]listenerwire.SessionSuccessors{}
	}
	l.replaced[successors.SessionID] = successors
}

func (l *rigListener) replacedAt(path, prefix, suffix string) (listenerwire.SessionSuccessors, bool) {
	rest, prefixed := strings.CutPrefix(path, prefix)
	session, suffixed := strings.CutSuffix(rest, suffix)
	if !prefixed || !suffixed {
		return listenerwire.SessionSuccessors{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	successors, found := l.replaced[session]
	return successors, found
}

func (l *rigListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if replaced, found := l.replacedAt(r.URL.Path, "/v1/registry/", ""); found {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(listenerwire.SessionInfo{
				SessionID: replaced.SessionID, State: listenerwire.SessionState("stopped"),
				Title: "a session the daemon of " + rigP + " replaced", Capabilities: []string{"steer"},
			})
			return
		}
		if replaced, found := l.replacedAt(r.URL.Path, "/v1/sessions/", "/successors"); found {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(replaced)
			return
		}
	}
	session, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/")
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
	case r.Method == http.MethodGet && registry && strings.Contains(r.URL.Query().Get("include"), "stopped"):
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": session, "state": "stopped"})
	default:
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}
}

const rigDeliveryRepository = "example-org/broker-delivery"
const rigDeliveryRepositoryID = 7385001

func rigGitHub(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	root := "/repos/" + rigDeliveryRepository
	switch {
	case r.Method == http.MethodGet && r.URL.Path == root+"/installation":
		_, _ = io.WriteString(w, `{"id":7385,"app_slug":"dispatch-rig","permissions":{"contents":"read","pull_requests":"read","metadata":"read"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7385/access_tokens":
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "ghs_broker_delivery", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"contents": "read", "pull_requests": "read", "metadata": "read"},
		})
	case r.Method == http.MethodGet && r.URL.Path == root:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": rigDeliveryRepositoryID, "full_name": rigDeliveryRepository, "default_branch": "main"})
	case r.Method == http.MethodGet && (r.URL.Path == root+"/commits/main" || r.URL.Path == root+"/commits/"+rigCommit):
		if strings.Contains(r.Header.Get("Accept"), "vnd.github.sha") {
			_, _ = io.WriteString(w, rigCommit)
		} else {
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": rigCommit})
		}
	case r.Method == http.MethodGet && r.URL.Path == root+"/compare/main..."+rigCommit:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "identical", "base_commit": map[string]string{"sha": rigCommit}, "commits": []any{},
		})
	case r.Method == http.MethodGet && (r.URL.Path == root+"/pulls" || r.URL.Path == root+"/commits/"+rigCommit+"/pulls"):
		_, _ = io.WriteString(w, `[]`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}
}

func rigAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func (r *dispatchBrokerRig) file(name, content string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.WriteFile(path, []byte(content+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

var rigSetupActor = map[string]string{"kind": "session", "id": "rig-setup"}

func (r *dispatchBrokerRig) setUp() {
	r.t.Helper()
	for _, project := range []struct{ key, name string }{{rigP, "The rig's project P"}, {rigQ, "The rig's project Q"}} {
		r.createProject(project.key, project.name)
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

func (r *dispatchBrokerRig) createProject(key, name string) {
	r.t.Helper()
	r.call(http.MethodPost, "/api/v2/projects", false, map[string]any{
		"key": key, "name": name, "default_assignee": r.broker.Operator, "actor": rigSetupActor,
	}, http.StatusCreated, nil)
}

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
		request.Header.Set("X-Dispatch-User", r.broker.Operator)
	} else {
		request.Header.Set("Authorization", "Bearer "+r.dispatch.token)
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

type rigDelivery struct {
	Target    string `json:"target"`
	Attempt   int    `json:"attempt"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
}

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
	if message.ID == "" || len(message.Deliveries) != 1 {
		r.t.Fatalf("Dispatch answered the message to role:%s on %s with %+v, want an id and one attempt", rigDaemonRole, issue, message)
	}
	attempt := message.Deliveries[0].Attempt
	settled := fmt.Sprintf("attempt %d of message %s to role:%s to settle", attempt, message.ID, rigDaemonRole)
	delivery := testwait.Until(r.t, settled, func() (rigDelivery, bool) {
		var read struct {
			Message struct {
				Deliveries []rigDelivery `json:"deliveries"`
			} `json:"message"`
		}
		r.call(http.MethodGet, "/api/v1/messages/"+message.ID, true, nil, http.StatusOK, &read)
		deliveries := read.Message.Deliveries
		if len(deliveries) != 1 || deliveries[0].Attempt != attempt {
			r.t.Fatalf("message %s has attempts %+v, want only its original attempt %d", message.ID, deliveries, attempt)
		}
		return deliveries[0], deliveries[0].State != "pending"
	})
	if delivery.SessionID != daemon {
		r.t.Fatalf("attempt %d of message %s to role:%s settled %s for session %q, want it recorded for %s", attempt, message.ID, rigDaemonRole, delivery.State, delivery.SessionID, daemon)
	}
	return message.ID, attempt
}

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
	r.settledFor(comment.ID, target, attempt, daemon)
	return comment.ID, target, attempt
}

func (r *dispatchBrokerRig) directPost(session string) (string, string, int) {
	r.t.Helper()
	target := "session:" + session
	var post struct {
		ID         string        `json:"id"`
		Deliveries []rigDelivery `json:"deliveries"`
	}
	r.call(http.MethodPost, "/api/v2/agents/"+session+"/comments", true, map[string]any{
		"body": "Which pull request does this run stand on?",
	}, http.StatusCreated, &post)
	if post.ID == "" || len(post.Deliveries) != 1 || post.Deliveries[0].Target != target {
		r.t.Fatalf("Dispatch answered the direct post to %s with %+v, want an id and one attempt for %s", session, post, target)
	}
	attempt := post.Deliveries[0].Attempt
	r.settledFor(post.ID, target, attempt, session)
	return post.ID, target, attempt
}

func (r *dispatchBrokerRig) settledFor(comment, target string, attempt int, session string) {
	r.t.Helper()
	var deliveries []rigDelivery
	if !testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool {
		var read struct {
			Comment struct {
				Deliveries []rigDelivery `json:"deliveries"`
			} `json:"comment"`
		}
		r.call(http.MethodGet, "/api/v1/comments/"+comment, true, nil, http.StatusOK, &read)
		deliveries = read.Comment.Deliveries
		for _, delivery := range deliveries {
			if delivery.Target != target || delivery.Attempt != attempt || delivery.State == "pending" {
				continue
			}
			if delivery.SessionID != session {
				r.t.Fatalf("attempt %d of %s in comment %s settled %s for session %q, want it recorded for %s", attempt, target, comment, delivery.State, delivery.SessionID, session)
			}
			return true
		}
		return false
	}) {
		r.t.Fatalf("attempt %d of %s in comment %s had not settled two minutes after the comment: %+v", attempt, target, comment, deliveries)
	}
}

func (r *dispatchBrokerRig) daemonPrincipal(boot []proxyRecord) string {
	r.t.Helper()
	for _, record := range boot {
		if record.Scheme != "DPoP" {
			continue
		}
		principal, err := ciphertest.Principal(ciphertest.Introspection(r.introspect(record.Token)))
		if err != nil {
			r.t.Fatalf("the principal of the daemon's broker token: %v", err)
		}
		return principal
	}
	r.t.Fatalf("the daemon's boot sent Dispatch no request under DPoP (the proxy recorded %+v), so its token's principal is unknown", boot)
	return ""
}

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

func (r *dispatchBrokerRig) during(do func()) []proxyRecord {
	r.t.Helper()
	mark := r.proxy.count()
	do()
	return r.recorded(r.proxy, mark)
}

func (r *dispatchBrokerRig) recorded(proxy *recordingProxy, mark int) []proxyRecord {
	r.t.Helper()
	records := proxy.since(r.t, mark)
	for _, record := range records {
		if record.Scheme == "DPoP" {
			r.introspectAt(proxy, record.Token)
		}
	}
	return records
}

func (r *dispatchBrokerRig) introspect(digest string) rigToken {
	r.t.Helper()
	return r.introspectAt(r.proxy, digest)
}

func (r *dispatchBrokerRig) introspectAt(proxy *recordingProxy, digest string) rigToken {
	r.t.Helper()
	if known, ok := r.tokens[digest]; ok {
		return known
	}
	token := rigToken(r.broker.Introspect(r.t, proxy.token(digest)))
	r.tokens[digest] = token
	return token
}

type rigRole struct {
	name, session, pod    string
	home, keyDir, subject string
	key                   *ecdsa.PrivateKey
}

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

func (role *rigRole) writeSubject(t *testing.T, token string) {
	t.Helper()
	if err := os.WriteFile(role.subject, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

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

func (r *dispatchBrokerRig) otherProjectRole() *rigRole {
	r.t.Helper()
	role := r.newRole("other", ciphertest.OtherProjectSession, "rig-pod-other")
	role.writeSubject(r.t, r.broker.MintSubjectToken(r.t, ciphertest.OtherProjectAccount, role.pod))
	return role
}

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

func dispatchNames(env []string) []string {
	var names []string
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); strings.Contains(name, "DISPATCH") {
			names = append(names, name)
		}
	}
	return names
}

type rigRun struct {
	stdout, stderr string
	code           int
}

func (run rigRun) outcome() string {
	printed := strings.TrimSpace(run.stdout + "\n" + run.stderr)
	line, _, _ := strings.Cut(printed, "\n")
	return fmt.Sprintf("exit %d: %s", run.code, line)
}

func (r *dispatchBrokerRig) command(role *rigRole, env []string, args ...string) rigRun {
	r.t.Helper()
	run := r.dispatchCommand(nil, role, env, args...)
	return r.ran(run, run.command.Run())
}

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

type dispatchRun struct {
	args           []string
	command        *exec.Cmd
	bound          context.Context
	stdout, stderr *bytes.Buffer
}

func (r *dispatchBrokerRig) dispatchCommand(spans []testwait.Span, role *rigRole, env []string, args ...string) dispatchRun {
	bound := testwait.Context(r.t, spans...)
	command := exec.CommandContext(bound, r.bun, append([]string{r.dispatchCLI}, args...)...)
	command.WaitDelay = time.Second
	command.Dir = role.home
	command.Env = env
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	return dispatchRun{args: args, command: command, bound: bound, stdout: &stdout, stderr: &stderr}
}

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

func (r *dispatchBrokerRig) daemonSubject() (string, string) {
	r.t.Helper()
	pod := "rig-daemon-pod-" + strings.ToLower(randomSuffix(r.t)[:6])
	return r.file("daemon-exchange-token-"+pod, r.broker.MintSubjectToken(r.t, ciphertest.DaemonExchangeAccount, pod)), pod
}

func (r *dispatchBrokerRig) daemonBoot(subject string) (config.Config, func(string) string) {
	return config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true}, getenvOf(map[string]string{
		cipherclient.BrokerURLVar: r.broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: subject,
	})
}

func (r *dispatchBrokerRig) daemonClient(subject string) (*dispatch.HTTPClient, http.RoundTripper) {
	r.t.Helper()
	cfg, getenv := r.daemonBoot(subject)
	settled, err := settleCredentials(r.t.Context(), cfg, "", "", 0, getenv, quietLogger())
	if err != nil {
		r.t.Fatalf("the daemon's boot under dispatch_token_broker: %v", err)
	}
	return daemonDispatchClient(cfg, settled.dispatch, ""), settled.dispatch
}

func (r *dispatchBrokerRig) daemonTokenClient(subject string) *cipherclient.Client {
	r.t.Helper()
	cfg, getenv := r.daemonBoot(subject)
	client, _, err := daemonBrokerClient(cfg, brokerReason(cfg), getenv, quietLogger())
	if err != nil {
		r.t.Fatalf("the daemon's broker client under dispatch_token_broker: %v", err)
	}
	return client
}

func (r *dispatchBrokerRig) sharedDaemonClient(sharedTokenFile string) *dispatch.HTTPClient {
	r.t.Helper()
	cfg := config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenFile: sharedTokenFile}
	return daemonDispatchClient(cfg, dispatch.BearerTransport(r.dispatch.token, http.DefaultTransport), "")
}

func (r *dispatchBrokerRig) otherProjectBrokerClient() *cipherclient.Client {
	r.t.Helper()
	return r.podBrokerClient("other-project-daemon-token", ciphertest.OtherProjectAccount, "rig-pod-other-daemon", ciphertest.OtherProjectSession)
}

func (r *dispatchBrokerRig) publicReaderClient() *http.Client {
	r.t.Helper()
	client := r.podBrokerClient("public-reader-token", rigPublicReaderAccount, "rig-pod-public-reader", rigPublicReaderSession)
	return &http.Client{Transport: cipherclient.NewTokenTransport(client, http.DefaultTransport)}
}

func (r *dispatchBrokerRig) podBrokerClient(file, account, pod, session string) *cipherclient.Client {
	r.t.Helper()
	subject := r.file(file, r.broker.MintSubjectToken(r.t, account, pod))
	getenv := getenvOf(map[string]string{cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: subject})
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		r.t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.broker.URL), Key: key, Subject: identity, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return client
}

func (r *dispatchBrokerRig) otherProjectDaemonClient() *dispatch.HTTPClient {
	r.t.Helper()
	return dispatch.New(r.url, api.DaemonAPIVersion(), cipherclient.NewTokenTransport(r.otherProjectBrokerClient(), http.DefaultTransport), dispatch.WritesAs(ciphertest.OtherProjectSession))
}

type rigClients struct {
	t      *testing.T
	stdin  io.WriteCloser
	lines  chan string
	stderr *syncBuffer
	next   int
}

type clientAnswer struct {
	ID      string          `json:"id"`
	OK      bool            `json:"ok"`
	Answer  json.RawMessage `json:"answer"`
	Message string          `json:"message"`
	Status  *int            `json:"status"`
	Code    *string         `json:"code"`
}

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

func (r *dispatchBrokerRig) startClients(role *rigRole, env []string) *rigClients {
	t := r.t
	t.Helper()
	command := exec.Command(r.bun, r.brokerClients)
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

type proxyRecord struct {
	At          time.Time
	Address     string
	Method      string
	Route       string
	Scheme      string
	Token       string
	Status      int
	Code        string
	HeldAttempt string
}

type recordingProxy struct {
	mu       sync.Mutex
	landed   *sync.Cond
	target   *url.URL
	records  []proxyRecord
	inFlight map[int]struct{}
	tokens   map[string]string
	arrived  chan struct{}
}

func newRecordingProxy() *recordingProxy {
	p := &recordingProxy{inFlight: map[int]struct{}{}, tokens: map[string]string{}, arrived: make(chan struct{}, 1)}
	p.landed = sync.NewCond(&p.mu)
	return p
}

func (p *recordingProxy) forward(base string) {
	target, err := url.Parse(base)
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	p.target = target
	p.mu.Unlock()
}

func (p *recordingProxy) at(address string) http.Handler {
	forward := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			p.mu.Lock()
			target := p.target
			p.mu.Unlock()
			out.SetURL(target)
		},
		FlushInterval: -1,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		record := proxyRecord{At: time.Now(), Address: address, Method: request.Method, Route: request.URL.RequestURI()}
		record.Scheme, record.Token = p.credential(request.Header.Get("Authorization"))
		if request.Method == http.MethodPost && strings.HasPrefix(request.URL.Path, "/api/v2/issues/") &&
			strings.HasSuffix(request.URL.Path, "/take") && request.Body != nil {
			body, err := io.ReadAll(request.Body)
			_ = request.Body.Close()
			if err != nil {
				http.Error(w, "read the fixture's task take", http.StatusBadGateway)
				return
			}
			request.Body = io.NopCloser(bytes.NewReader(body))
			var take struct {
				HeldAttempt string `json:"held_attempt"`
			}
			if json.Unmarshal(body, &take) == nil {
				record.HeldAttempt = take.HeldAttempt
			}
		}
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
		defer func() {
			record.Status = answer.status
			if record.Status == 0 {
				record.Status = http.StatusOK
			}
			if record.Status/100 != 2 {
				var refusal struct {
					Code string `json:"code"`
				}
				if json.Unmarshal(answer.plain(), &refusal) == nil {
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
			request.Header.Del("Accept-Encoding")
			forward.ServeHTTP(answer, request)
		} else {
			http.Error(answer, "the rig's proxy has no Dispatch yet", http.StatusServiceUnavailable)
		}
	})
}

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

func (p *recordingProxy) token(digest string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tokens[digest]
}

func (p *recordingProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.records)
}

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

func (p *recordingProxy) since(t *testing.T, mark int) []proxyRecord {
	t.Helper()
	var records []proxyRecord
	testwait.Returns(t, fmt.Sprintf("every request the proxy recorded from %d on to land", mark), func() { records = p.landedSince(mark) })
	return records
}

func (p *recordingProxy) landedSince(mark int) []proxyRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.inFlightFrom(mark) {
		p.landed.Wait()
	}
	return append([]proxyRecord(nil), p.records[mark:]...)
}

func (p *recordingProxy) inFlightFrom(mark int) bool {
	for index := range p.inFlight {
		if index >= mark {
			return true
		}
	}
	return false
}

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

func (a *answerRecorder) plain() []byte {
	if a.Header().Get("Content-Encoding") != "gzip" {
		return a.body.Bytes()
	}
	unpacked, err := gzip.NewReader(&a.body)
	if err != nil {
		return nil
	}
	body, _ := io.ReadAll(unpacked)
	return body
}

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

func (w rigWrite) mutations() []proxyRecord {
	var written []proxyRecord
	for _, record := range w.records {
		if record.Method != http.MethodGet {
			written = append(written, record)
		}
	}
	return written
}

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

func refusal(err error) (int, string) {
	var refused *dispatch.Error
	if errors.As(err, &refused) {
		return refused.Status, refused.Code
	}
	return 0, ""
}

type rigReport struct {
	r    *dispatchBrokerRig
	text strings.Builder
}

func (r *dispatchBrokerRig) report(title string) *rigReport {
	report := &rigReport{r: r}
	fmt.Fprintf(&report.text, "# %s\n\n", title)
	return report
}

func (p *rigReport) say(format string, args ...any) {
	fmt.Fprintf(&p.text, format+"\n\n", args...)
}

func (p *rigReport) quote(text string) {
	fmt.Fprintf(&p.text, "```\n%s\n```\n\n", strings.TrimRight(text, "\n"))
}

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

func (r *dispatchBrokerRig) namesP(record proxyRecord) bool {
	names := r.names(record)
	return strings.HasSuffix(names, " of "+rigP) || names == "project "+rigP
}

type eventHeader struct {
	Seq  int64  `json:"seq"`
	Type string `json:"type"`
}

func eventAt(events []json.RawMessage, seq int64) json.RawMessage {
	for _, event := range events {
		var header eventHeader
		if json.Unmarshal(event, &header) == nil && header.Seq == seq {
			return event
		}
	}
	return nil
}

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
	onP := r.daemonCall("PostComment on "+r.pIssue, false, func() error {
		return client.PostComment(ctx, r.pIssue, "The daemon's notice on an issue of its own project.", "")
	})
	onQ := r.daemonCall("PostComment on "+r.qIssue, false, func() error {
		return client.PostComment(ctx, r.qIssue, "The daemon's notice on an issue of another project.", "")
	})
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
		return client.PutStep(ctx, r.qIssue, stepID, stepWritten(step))
	})
	ratingOnQ := r.daemonCall("PutStepRating on "+r.qIssue, false, func() error {
		return client.PutStepRating(ctx, r.qIssue, stepID, daemonRating(step))
	})
	planOnQ := r.daemonCall("PutPlan on "+r.qIssue, false, func() error {
		return client.PutPlan(ctx, r.qIssue, uuid.NewString(), daemonPlan())
	})
	holdersOnQ := r.daemonCall("PutRoleHolders on "+r.qIssue, false, func() error {
		return client.PutRoleHolders(ctx, r.qIssue, []dispatch.RoleHolder{})
	})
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
	outside := r.daemonCall("PostComment on "+r.pIssue+", sent to an origin DISPATCH_PROOF_ORIGINS does not name", false, func() error {
		return dispatch.New(r.outside, api.DaemonAPIVersion(), transport, dispatch.WritesAs(dispatch.DaemonSession(rigP))).PostComment(ctx, r.pIssue, "The daemon's notice at an address Dispatch was not told of.", "")
	})
	role := r.registeredRole("k2")
	on := r.environment(role, "")
	whoamiOn := r.command(role, on, "whoami")

	shared := r.file("dispatch-shared-token", r.dispatch.token)
	bearer := r.sharedDaemonClient(shared)
	offP := r.daemonCall("PostComment on "+r.pIssue, false, func() error {
		return bearer.PostComment(ctx, r.pIssue, "The daemon's notice under the shared token, on an issue of its project.", "")
	})
	offQ := r.daemonCall("PostComment on "+r.qIssue, false, func() error {
		return bearer.PostComment(ctx, r.qIssue, "The daemon's notice under the shared token, on an issue of another project.", "")
	})
	off := r.environment(role, shared)
	whoamiOff := r.command(role, off, "whoami")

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

const k3Lifetime = 420 * time.Second

var k3Writes = []time.Duration{0, 60 * time.Second, 300 * time.Second, 450 * time.Second}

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
			err := daemonClient.PostComment(ctx, r.pIssue, "A comment of the daemon's, made as long after its start as the rig asked.", "")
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

type roleRefs struct {
	asks      map[string]string
	documents map[string]string
}

func (r *dispatchBrokerRig) commandWrite(role *rigRole, env []string, write string, args ...string) rigWrite {
	r.t.Helper()
	var out rigRun
	records := r.during(func() { out = r.command(role, env, args...) })
	return rigWrite{write: write, client: "the dispatch command", ok: out.code == 0, outcome: out.outcome(), records: records}
}

type commandCall struct {
	write string
	args  []string
}

func (r *dispatchBrokerRig) commandWrites(role *rigRole, env []string, calls ...commandCall) []rigWrite {
	r.t.Helper()
	runs, marks := make([]dispatchRun, len(calls)), make([]int, len(calls))
	for i, call := range calls {
		lane := r.lanes[i]
		marks[i] = lane.proxy.count()
		runs[i] = r.dispatchCommand(nil, role, append(slices.Clone(env), "DISPATCH_URL="+lane.url), call.args...)
		if err := runs[i].command.Start(); err != nil {
			r.ran(runs[i], err)
		}
	}
	writes := make([]rigWrite, len(calls))
	for i, call := range calls {
		out := r.ran(runs[i], runs[i].command.Wait())
		writes[i] = rigWrite{write: call.write, client: "the dispatch command", ok: out.code == 0, outcome: out.outcome(),
			records: r.recorded(r.lanes[i].proxy, marks[i])}
	}
	return writes
}

func (r *dispatchBrokerRig) commandScript(role *rigRole, env []string, run string, refs *roleRefs, inbox string, more ...commandCall) []rigWrite {
	r.t.Helper()
	issue := r.pIssue
	body := r.file("handoff-"+run+".json", fmt.Sprintf(`{"schemaVersion": 1, "phase": "implement", "issue": %q, "summary": "the %s run's handoff through the dispatch command"}`, issue, run))
	question := "The " + run + " run asks through the dispatch command: does a person read this ask on " + issue + "?"
	name := "rig-" + run + "-command.md"
	writes := r.commandWrites(role, env,
		commandCall{"handoff-write", []string{"handoff-write", "--issue", issue, "--phase", "implement", "--body-file", body}},
		commandCall{"result", []string{"result", "--issue", issue, "--check", rigCheck, "--verdict", "pass", "--commit", rigCommit,
			"--surface", "api", "--run", "bash scripts/e2e/dispatch-broker.sh", "--observed", "the " + run + " run's result through the dispatch command",
			"--negative-control", "a token of another session is refused 403 SESSION_SCOPE on an upload into the conversation of this role"}},
		commandCall{"comment", []string{"comment", "--issue", issue, "--body", "The " + run + " run's comment through the dispatch command."}},
		commandCall{"message", []string{"message", "--issue", issue, "--body", "The " + run + " run's message through the dispatch command."}},
		commandCall{"ask", []string{"ask", "--issue", issue, "--question", question,
			"--option", "Yes: the ask reached the person's Inbox.", "--option", "No: the ask reached nobody."}},
		commandCall{"artifact", []string{"artifact", "--issue", issue, "--name", name, "--content", "# The " + run + " run's document through the dispatch command\n"}},
		commandCall{"claim", []string{"claim", "--issue", issue}},
		commandCall{"the session's own conversation file", []string{"message", "--in-reply-to", inbox,
			"--body", "The " + run + " run's picture through the dispatch command.", "--image", r.picture()}},
	)
	if refs.asks["cli"] == "" {
		refs.asks["cli"] = r.askID(issue, question)
	}
	if refs.documents["cli"] == "" {
		refs.documents["cli"] = name
	}
	return append(writes, r.commandWrites(role, env, append([]commandCall{
		{"comment --reply-to-ask", []string{"comment", "--issue", issue, "--reply-to-ask", refs.asks["cli"],
			"--body", "The " + run + " run's reply to the ask through the dispatch command."}},
		{"doc-edit", []string{"doc-edit", "--issue", issue, "--artifact", refs.documents["cli"],
			"--ops-json", fmt.Sprintf(`[{"op":"insert","after":"end","markdown":"The %s run's edit through the dispatch command."}]`, run)}},
		{"claim --release", []string{"claim", "--issue", issue, "--release"}},
	}, more...)...)...)
}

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
		"actor": actor, "check": rigCheck, "verdict": "pass", "commit": rigCommit, "surface": "api",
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

type daemonRefs struct {
	document, edited, ask, session                string
	projectEvent, foreignEvent                    int64
	replier, message, comment, mention            string
	direct, directTarget                          string
	messageAttempt, mentionAttempt, directAttempt int
	tasks                                         *daemonTaskRefs
}

func daemonStep(key string, started time.Time) record.StepRecord {
	return record.StepRecord{
		Task: "default", Step: 0, Kind: "retro", Role: "implementer", Type: "",
		Agent: "legion-example-" + strings.ToLower(key) + "-implementer", Generation: 1, StartedAt: &started,
		StartCommit: new(rigCommit), EndCommit: new(rigCommit),
	}
}

func stepWritten(step record.StepRecord) report.StepWrite {
	return report.StepWrite{StepRun: stepRunOf(step)}
}

func daemonRating(step record.StepRecord) report.StepRatingWrite {
	return report.StepRatingWrite{StepRun: stepRunOf(step), Rating: new(4), RatingReason: new("The rig's retro rates the plan its issue ran.")}
}

func daemonPlan() report.PlanWrite {
	return report.PlanWrite{Generation: new(int64(1)), Source: new("default"),
		Tasks: []report.PlanTaskInput{{ID: "default", Steps: []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}}}
}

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
	call("CheckProjectRead", true, func() error { return client.CheckProjectRead(ctx, rigP) })
	call("ListChildren", true, func() error { _, err := client.ListChildren(ctx, issueKey); return err })
	call("ReadTaskImportSteps", true, func() error { _, err := client.ReadTaskImportSteps(ctx, issueKey); return err })
	call("RankOrder", true, func() error { _, err := client.RankOrder(ctx, rigP); return err })
	call("DeliveryRank", true, func() error {
		_, err := client.DeliveryRank(ctx, rigP, nil, []string{issueKey}, nil, []string{issueKey})
		return err
	})
	call("IssueRow", true, readIssue)
	call("WebhookAppInstalled", true, func() error {
		_, err := client.WebhookAppInstalled(ctx, "example-org/example-repo")
		return err
	})
	call("ProjectDefaultRepo", true, func() error { _, err := client.ProjectDefaultRepo(ctx, rigP); return err })
	call("SetStatusAt", false, func() error { _, err := client.SetStatusAt(ctx, issue, "in_progress"); return err })
	call("IssueRow", true, readIssue)
	call("SetStatusAtKeyed", false, func() error {
		_, err := client.SetStatusAtKeyed(ctx, issue, "in_progress", "legion:set_status:"+issueKey+":"+uuid.NewString())
		return err
	})
	call("IssueRow", true, readIssue)
	call("HandOver", false, func() error { return client.HandOver(ctx, issue, "todo") })
	call("PostComment", false, func() error { return client.PostComment(ctx, issueKey, "The daemon's notice on its own issue.", "") })
	call("PostNoticeComment", false, func() error {
		return client.PostNoticeComment(ctx, issueKey,
			fmt.Sprintf("The %s run's queued daemon notice.\n\n<!-- legion-outbox:%d -->", run, since.UnixNano()),
			"legion-notice-rig-"+run+"-"+uuid.NewString(), &dispatchbody.ArtifactRefusal{Status: 403, Code: "PROJECT_SCOPE"})
	})
	name, slug := "rig-"+run+"-daemon.md", ""
	call("UploadArtifact", false, func() error {
		var err error
		slug, err = client.UploadArtifact(ctx, issueKey, name, "# The "+run+" run's daemon document\n", "legion-document-rig-"+run+"-"+uuid.NewString())
		return err
	})
	if refs.document == "" && slug != "" {
		refs.document = r.artifacts(issueKey)[slug]
	}
	call("PutGatedSteps", false, func() error { return client.PutGatedSteps(ctx, rigP, []string{}) })
	call("PutProjectController", false, func() error {
		_, err := client.PutProjectController(ctx, rigP, dispatch.ProjectControllerPublication{})
		return err
	})
	call("PutDesignGates", false, func() error { return client.PutDesignGates(ctx, issueKey, []dispatch.DesignGateDocument{}, nil) })
	call("PutRoleHolders", false, func() error { return client.PutRoleHolders(ctx, issueKey, []dispatch.RoleHolder{}) })
	endedAt := time.Now().UTC().Truncate(time.Microsecond)
	stepID, step := uuid.NewString(), daemonStep(issueKey, endedAt.Add(-time.Second))
	step.EndedAt = &endedAt
	step.Result = new("passed")
	call("PutStep", false, func() error { return client.PutStep(ctx, issueKey, stepID, stepWritten(step)) })
	call("PutStepRating", false, func() error { return client.PutStepRating(ctx, issueKey, stepID, daemonRating(step)) })
	call("PutStepExperiment", false, func() error {
		return client.PutStepExperiment(ctx, issueKey, stepID, report.StepExperimentWrite{
			StepRun: report.StepRun{StepIdentity: stepIdentityOf(step)}, Experiment: new("memory"), Variant: new("off")})
	})
	call("PutStepCommits", false, func() error {
		commits, _ := stepCommitsOf(step)
		return client.PutStepCommits(ctx, issueKey, stepID, commits)
	})
	call("IssueStepEnds", true, func() error {
		ends, err := client.IssueStepEnds(ctx, issueKey)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(ends, func(got report.StepRecord) bool {
			return got.ID == stepID && got.Agent == step.Agent && got.Generation == int64(step.Generation) &&
				got.EndedAt != nil && got.EndedAt.Equal(*step.EndedAt)
		}) {
			return fmt.Errorf("IssueStepEnds(%s) did not return the end of step %s", issueKey, stepID)
		}
		return nil
	})
	call("PutPlan", false, func() error { return client.PutPlan(ctx, issueKey, uuid.NewString(), daemonPlan()) })
	call("PutAttestation", false, func() error {
		return client.PutAttestation(ctx, issueKey, dispatch.AttestationKey{Generation: 1, Task: "default", Attester: "default", Place: 3},
			report.AttestationWrite{Step: &stepID, Entry: new(int64(1)), Attempt: new(int64(1)), SourceHead: new(rigCommit), ReadHead: new(rigCommit), Verdict: new("pass")})
	})
	call("ReleaseClaim", false, func() error { return client.ReleaseClaim(ctx, issueKey) })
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
		return client.ReplyToMessage(ctx, refs.message, refs.mention, refs.messageAttempt, refs.replier, "The "+run+" run's daemon answers the message's delivery.")
	})
	call("ReplyToComment", false, func() error {
		return client.ReplyToComment(ctx, refs.comment, refs.mention, refs.mentionAttempt, refs.replier, "The "+run+" run's daemon answers the mention's delivery.")
	})
	call("ReplyToDirectPost", false, func() error {
		return client.ReplyToDirectPost(ctx, refs.direct, refs.directTarget, refs.directAttempt, refs.replier, "The "+run+" run's daemon answers a direct post.")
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
	call("EachEventBetween", true, func() error {
		events, err := client.EventsAfter(ctx, issueKey, 0)
		if err != nil {
			return err
		}
		var all []int64
		for _, event := range events {
			var head struct {
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(event, &head); err != nil {
				return fmt.Errorf("read the sequence of an event of %s: %w", issueKey, err)
			}
			all = append(all, head.Seq)
		}
		if len(all) < 2 {
			return fmt.Errorf("the event log of %s holds %d events, want two or more to read a range of", issueKey, len(all))
		}
		for _, read := range []struct {
			upTo int64
			want []int64
		}{{upTo: 0, want: all}, {upTo: all[len(all)-2], want: all[:len(all)-1]}} {
			var seen []int64
			if err := client.EachEventBetween(ctx, issueKey, 0, read.upTo, func(seq int64, _ json.RawMessage) (bool, error) {
				seen = append(seen, seq)
				return true, nil
			}); err != nil {
				return fmt.Errorf("read the events of %s up to %d: %w", issueKey, read.upTo, err)
			}
			if read.upTo == 0 && len(seen) > len(read.want) {
				seen = seen[:len(read.want)]
			}
			if !slices.Equal(seen, read.want) {
				return fmt.Errorf("the events of %s up to %d begin %v, want %v, as EventsAfter served them", issueKey, read.upTo, seen, read.want)
			}
		}
		return nil
	})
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
	call("NoticeBodiesSince", true, func() error { _, err := client.NoticeBodiesSince(ctx, issueKey, since); return err })
	call("Approval", true, func() error { _, err := client.Approval(ctx, refs.document); return err })
	call("ApprovedVersionBefore", true, func() error { _, _, err := client.ApprovedVersionBefore(ctx, refs.document, 2); return err })
	call("ArtifactChanges", true, func() error { _, err := client.ArtifactChanges(ctx, refs.edited, 1, 2); return err })
	call("VersionBlocks", true, func() error { _, err := client.VersionBlocks(ctx, refs.document, 1); return err })
	call("PlanDocument", true, func() error { _, err := client.PlanDocument(ctx, refs.document, 1); return err })
	item, effect := (since.UnixNano()%1_000_000_000)*256+int64(crc32.ChecksumIEEE([]byte(run))%256)+1, int64(1)
	call("OutageJoin", false, func() error {
		_, err := client.OutageJoin(ctx, dispatch.OutageJoin{Project: rigP, Item: item, Effect: effect, Kind: "start",
			Subject: issueKey + "/task", Episode: 1, LastError: "the " + run + " run's outage join through the daemon's client"})
		return err
	})
	call("OutageEnd", false, func() error { return client.OutageEnd(ctx, rigP, item, effect+1) })
	call("PostRoleFailure", false, func() error {
		return client.PostRoleFailure(ctx, issueKey, dispatch.RoleFailure{Kind: "start_failed", Role: "implementer",
			Session: refs.session, Cause: "launch_refused", Detail: "the " + run + " run's failed start through the daemon's client",
			Launch: uint64(crc32.ChecksumIEEE([]byte(run))%1000) + 1, At: since.UTC()})
	})
	writes = append(writes, r.daemonTaskScript(client, refs)...)
	return writes
}

// rigOutsideArchitect is the architect session that the outside team's issue publishes. An outside
// take names it as the executing team's current architect.
const rigOutsideArchitect = "rig-outside-team-architect"

type daemonTaskRefs struct {
	issue, steps, imported, delivery string
	plan, worker, step, stepBinding  string
	// outside is the issue of the outside team that takes the handback task of issue, and handback
	// is the release that its hand back names.
	outside, handback        string
	importBody, continuation json.RawMessage
	grants                   map[string]dispatch.TaskGrant
	requests, bindings       map[string]string
	receipt                  report.Receipt
	release                  dispatch.TaskRelease
	waitID                   string
	started, wakeAt          time.Time
}

func (r *dispatchBrokerRig) daemonTaskFixtures(worker string) *daemonTaskRefs {
	r.t.Helper()
	refs := &daemonTaskRefs{
		issue:    r.createIssue(rigP, "The broker's native task workflow", ""),
		steps:    r.createIssue(rigP, "The broker's retained step reports", ""),
		imported: r.createIssue(rigP, "The broker's imported workflow", ""),
		delivery: r.createIssue(rigP, "The broker's verified delivery",
			":::requirement{#delivery}\nThe daemon requests verified close using standing evidence.\n:::\n"),
		outside:  r.createIssue(rigP, "The broker's outside team", ""),
		handback: uuid.NewString(),
		plan:     uuid.NewString(), worker: worker, step: uuid.NewString(), stepBinding: uuid.NewString(),
		grants: map[string]dispatch.TaskGrant{}, requests: map[string]string{}, bindings: map[string]string{},
		waitID: uuid.NewString(), started: time.Now().UTC().Truncate(time.Microsecond),
		wakeAt: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond),
	}
	for _, issue := range []string{refs.issue, refs.steps, refs.imported, refs.outside} {
		r.call(http.MethodPatch, "/api/v1/issues/"+issue, true,
			map[string]any{"labels": []string{"legion"}, "status": "in_progress"}, http.StatusOK, nil)
	}
	for _, task := range []string{"wait", "mismatch", "release", "handback"} {
		refs.requests[task], refs.bindings[task] = uuid.NewString(), uuid.NewString()
	}
	team, imported, plan := uuid.NewString(), uuid.NewString(), uuid.NewString()
	encode := func(value any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			r.t.Fatal(err)
		}
		return raw
	}
	refs.importBody = encode(map[string]any{
		"import_id": imported,
		"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
			"tasks": []map[string]any{
				{"id": "build", "role": "implementer", "merges": false},
				{"id": "default", "role": "tester", "type": "testing", "merges": false},
			}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
	})
	run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")),
		[]byte(refs.imported+"/1/default/step/2/1"))
	refs.continuation = encode(map[string]any{
		"import_id": imported, "plan_id": plan, "generation": 1, "start": 1,
		"attempt": map[string]any{
			"id": run.String(), "task": "default", "team_run": team, "current": true,
			"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2,
			"started_at": refs.started,
			"launches": []map[string]any{{
				"number": 1, "session": worker, "agent_key": "broker-continuing-tester",
				"binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
				"placement":  report.Placement{Workspace: "issue", PlaceKey: "legion/" + refs.imported, Revision: rigCommit},
			}},
		},
	})
	r.call(http.MethodPatch, "/api/v1/issues/"+refs.delivery, true,
		map[string]any{"repo": rigDeliveryRepository}, http.StatusOK, nil)
	r.call(http.MethodPost, "/api/v1/issues/"+refs.delivery+"/artifacts", false, map[string]any{
		"actor": rigSetupActor, "name": "verification.md",
		"content": ":::check{#delivered when=\"default_branch\"}\nThe default branch carries the document.\n:::\n",
	}, http.StatusCreated, nil)
	r.call(http.MethodPost, "/api/v1/issues/"+refs.delivery+"/results", true, map[string]any{
		"check": "delivered", "commit": rigCommit, "verdict": "pass", "surface": "api",
		"run": "bash scripts/e2e/dispatch-broker.sh", "observed": "The document is present on the default branch.",
		"negative_control": "Removing the standing check result prevents verified close.",
	}, http.StatusCreated, nil)
	recordScratchProtectedMergesIn(r.t, r.dispatch.database, rigDeliveryRepository, rigDeliveryRepositoryID,
		scratchProtectedMerge{issue: refs.delivery, commit: rigCommit})
	return refs
}

func (r *dispatchBrokerRig) daemonTaskScript(client *dispatch.HTTPClient, daemon *daemonRefs) []rigWrite {
	r.t.Helper()
	if daemon.tasks == nil {
		daemon.tasks = r.daemonTaskFixtures(daemon.session)
	}
	refs, ctx := daemon.tasks, r.t.Context()
	var writes []rigWrite
	call := func(name string, read bool, do func() error) {
		r.t.Helper()
		writes = append(writes, r.daemonCall(name, read, do))
	}
	var issue dispatch.Issue
	call("IssueRow", true, func() error {
		var err error
		issue, err = client.IssueRow(ctx, refs.issue)
		return err
	})
	call("CheckIssueAdmission", false, func() error {
		revision, err := client.CheckIssueAdmission(ctx, refs.issue, issue.LastSeq, uuid.NewString(), false)
		if err == nil && revision != issue.LastSeq {
			return fmt.Errorf("checked admission at revision %d, want %d", revision, issue.LastSeq)
		}
		return err
	})
	call("PutTaskPlan", false, func() error {
		_, err := client.PutTaskPlan(ctx, refs.issue, refs.plan, dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner",
			Tasks: []dispatch.WorkflowTask{
				{ID: "wait", Role: "tester", Type: "testing", Needs: []string{}, Merges: new(false)},
				{ID: "mismatch", Role: "tester", Type: "testing", Needs: []string{}, Merges: new(false)},
				{ID: "release", Role: "tester", Type: "testing", Needs: []string{}, Merges: new(false)},
				{ID: "handback", Role: "tester", Type: "testing", Needs: []string{}, Merges: new(false), Repository: rigDeliveryRepository},
			},
		})
		return err
	})
	call("IssuePullRequests", true, func() error { _, err := client.IssuePullRequests(ctx, refs.issue); return err })
	slot := func(name string) dispatch.WorkflowTaskSlot {
		r.t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		call("WorkflowSnapshot", true, func() error {
			var err error
			snapshot, err = client.WorkflowSnapshot(ctx, refs.issue)
			return err
		})
		for _, task := range snapshot.Tasks {
			if task.ID == name {
				return task
			}
		}
		r.t.Fatalf("%s's workflow has no task %s: %+v", refs.issue, name, snapshot.Tasks)
		return dispatch.WorkflowTaskSlot{}
	}
	team := uuid.NewSHA1(uuid.NameSpaceOID, []byte(refs.issue+"/team")).String()
	for _, name := range []string{"wait", "mismatch", "release"} {
		task := slot(name)
		call("TakeTask", false, func() error {
			grant, err := client.TakeTask(ctx, refs.issue, task.Key, dispatch.TaskTake{
				TeamRun: team, RequestID: refs.requests[name], ReadinessRevision: task.ReadinessRevision,
			})
			if err == nil {
				refs.grants[name] = grant
			}
			return err
		})
		task = slot(name)
		grant := refs.grants[name]
		if name == "release" {
			call("CloseTaskRelease", false, func() error {
				released, err := client.CloseTaskRelease(ctx, refs.issue, task.Key,
					dispatch.TaskReleaseClose{TeamRun: team, Attempt: grant.Attempt})
				if err == nil {
					refs.release = released
				}
				return err
			})
			call("OpenTaskRelease", false, func() error {
				_, err := client.OpenTaskRelease(ctx, refs.issue, task.Key, dispatch.TaskReleaseOpen{
					TeamRun: team, ReleaseID: refs.release.ReleaseID, Ended: []dispatch.TaskLaunchEnd{},
				})
				return err
			})
			continue
		}
		session := refs.worker
		if name == "mismatch" {
			session = ""
		}
		call("ConfirmTaskLaunch", false, func() error {
			_, err := client.ConfirmTaskLaunch(ctx, refs.issue, grant.Attempt, 1, report.Binding{
				TeamRun: team, BindingID: refs.bindings[name], Session: session,
				ReadinessRevision: task.ReadinessRevision, Revision: rigCommit,
			})
			return err
		})
		launch := claim.TaskLaunch{Issue: refs.issue, Task: task.Key, Attempt: grant.Attempt, Launch: 1}
		proof := claim.TaskLaunchProof{TeamRun: team, BindingID: refs.bindings[name]}
		if name == "mismatch" {
			call("EndTaskCheckoutMismatch", false, func() error {
				_, err := client.EndTaskCheckoutMismatch(ctx, launch, proof)
				return err
			})
			continue
		}
		call("TaskLaunchEligible", true, func() error {
			eligible, err := client.TaskLaunchEligible(ctx, launch, session, proof)
			if err == nil && !eligible {
				return fmt.Errorf("%s's exact confirmed launch is not eligible", refs.issue)
			}
			return err
		})
		call("TaskLaunchText", true, func() error {
			word, err := client.TaskLaunchText(ctx, launch, session, proof)
			if err == nil && !word.Eligible {
				return fmt.Errorf("Dispatch does not call %s's exact confirmed launch eligible beside its text", refs.issue)
			}
			return err
		})
		call("PutTaskLaunchExecution", false, func() error {
			return client.PutTaskLaunchExecution(ctx, refs.issue, grant.Attempt, 1, report.LaunchExecution{
				TeamRun: team, BindingID: proof.BindingID, ExecutionModel: new("anthropic/claude-opus-5-5"),
			})
		})
		waitProof := report.TaskWaitProof{
			Task: task.Key, Attempt: grant.Attempt, Launch: 1, Session: session, TeamRun: team, BindingID: proof.BindingID,
		}
		declaration := report.TaskWaitDeclaration{
			TaskWaitProof: waitProof, WaitingOn: "The independent dependency is not ready.", WakeAt: refs.wakeAt,
		}
		call("DeclareTaskWaitBody", false, func() error {
			body, err := json.Marshal(map[string]report.TaskWaitDeclaration{"task_wait": declaration})
			if err != nil {
				return err
			}
			// Dispatch gives the stored answer to a repeated key to each session of one login, so each daemon has its own.
			answer, err := client.DeclareTaskWaitBody(ctx, refs.issue, uuid.NewString(), body)
			if err == nil && (answer.Status != http.StatusOK || !answer.Echoed) {
				return fmt.Errorf("the body of the declared wait returned HTTP %d, echoed %t, with body %s", answer.Status, answer.Echoed, answer.Body)
			}
			return err
		})
		call("DeclareTaskWait", false, func() error {
			_, err := client.DeclareTaskWait(ctx, refs.issue, refs.waitID, declaration)
			return err
		})
		call("EndTaskWait", false, func() error {
			_, err := client.EndTaskWait(ctx, refs.issue, refs.waitID, report.TaskWaitEnd{TaskWaitProof: waitProof})
			return err
		})
	}
	// The outside team of refs.outside takes the handback task and gives it back before the launch it
	// reserved was confirmed, as a team does whose stop came before that launch started. The daemon
	// proves the team's project, so the hand back is a real act that the broker must pass, and the
	// row checks the open release that it answers and the slot that it leaves.
	outside := uuid.NewSHA1(uuid.NameSpaceOID, []byte(refs.outside+"/team")).String()
	call("PutRoleHolders", false, func() error {
		return client.PutRoleHolders(ctx, refs.outside, []dispatch.RoleHolder{{Role: "architect", Session: rigOutsideArchitect}})
	})
	handback := slot("handback")
	call("TakeTask", false, func() error {
		grant, err := client.TakeTask(ctx, refs.issue, handback.Key, dispatch.TaskTake{
			TeamRun: outside, RequestID: refs.requests["handback"], ReadinessRevision: handback.ReadinessRevision,
			TeamIssue: refs.outside, ArchitectSession: rigOutsideArchitect,
			Capability: &dispatch.TaskCapability{Repository: rigDeliveryRepository, Role: "tester"},
		})
		if err == nil {
			refs.grants["handback"] = grant
		}
		return err
	})
	call("HandBackTaskRelease", false, func() error {
		given, err := client.HandBackTaskRelease(ctx, refs.issue, handback.Key, dispatch.TaskReleaseHandback{
			TeamRun: outside, Attempt: refs.grants["handback"].Attempt, Launch: 1, BindingID: refs.bindings["handback"],
			ReleaseID: refs.handback,
		})
		if err != nil {
			return err
		}
		if given.ClosedAt != nil || given.ReleaseID != refs.handback {
			return fmt.Errorf("the hand back of %s task %s answered %+v, want the open release %s", refs.issue, handback.Key, given, refs.handback)
		}
		snapshot, err := client.WorkflowSnapshot(ctx, refs.issue)
		if err != nil {
			return err
		}
		for _, task := range snapshot.Tasks {
			if task.Key == handback.Key && (task.Attempt != "" || task.ClosedAt != nil || task.ReleaseID != refs.handback || !task.Ready) {
				return fmt.Errorf("after the hand back %s task %s is %+v, want it open, ready and unheld under release %s",
					refs.issue, handback.Key, task, refs.handback)
			}
		}
		return nil
	})
	call("OutsideTaskGrants", true, func() error { _, err := client.OutsideTaskGrants(ctx, rigP); return err })
	call("CheckPreparedPull", false, func() error {
		_, err := client.CheckPreparedPull(ctx, r.pDaemon, dispatch.PreparedPullCheck{
			Repository: rigDeliveryRepository, Branch: "legion/" + r.pDaemon, Task: "default",
			Generation: 1, Attempt: 1, Inputs: map[string]string{"work": rigCommit},
		})
		return err
	})
	step := record.StepRecord{
		Task: "default", Step: 1, Kind: "step", Role: "implementer", Type: "implementation",
		Agent: "broker-report-worker", Generation: 1, StartedAt: &refs.started,
	}
	call("PutStep", false, func() error {
		return client.PutStep(ctx, refs.steps, refs.step, stepWritten(step))
	})
	for launch := uint64(1); launch <= 3; launch++ {
		call("BindReportLaunch", false, func() error {
			return client.BindReportLaunch(ctx, refs.steps, refs.step, launch,
				report.Binding{Session: refs.worker, Start: 1,
					BindingID: uuid.NewSHA1(uuid.MustParse(refs.stepBinding), []byte(strconv.FormatUint(launch, 10))).String()})
		})
		switch launch {
		case 1:
			call("RetireReportLaunch", false, func() error {
				_, err := client.RetireReportLaunch(ctx, refs.steps, refs.step, launch)
				return err
			})
		case 2:
			call("CancelReportLaunch", false, func() error { return client.CancelReportLaunch(ctx, refs.steps, refs.step, launch) })
		}
	}
	call("SealReportLaunch", false, func() error {
		_, err := client.SealReportLaunch(ctx, refs.steps, refs.step, 4)
		return err
	})
	submission := report.Submission{Launch: 3,
		BindingID: uuid.NewSHA1(uuid.MustParse(refs.stepBinding), []byte("3")).String(), Session: refs.worker,
		Facts: report.Facts{Summary: "The retained worker reports its change.", Commit: rigCommit, Body: `{}`}}
	call("SubmitRunReport", false, func() error {
		receipt, err := client.SubmitRunReport(ctx, refs.steps, refs.step, submission)
		if err == nil {
			refs.receipt = receipt
		}
		return err
	})
	call("ReturnRunReport", false, func() error {
		return client.ReturnRunReport(ctx, refs.steps, refs.step, refs.receipt.ID, "The worker must record the corrected summary.")
	})
	submission.AfterReceipt, submission.Summary = refs.receipt.ID, "The retained worker reports its corrected change."
	call("SubmitRunReportBody", false, func() error {
		body, err := json.Marshal(submission)
		if err != nil {
			return err
		}
		key, err := dispatch.ForwardReportKey(refs.steps, refs.step, submission)
		if err != nil {
			return err
		}
		answer, err := client.SubmitRunReportBody(ctx, refs.steps, refs.step, key, body)
		if err != nil {
			return err
		}
		if answer.Status != http.StatusOK {
			return fmt.Errorf("report body submission returned HTTP %d with body %s", answer.Status, answer.Body)
		}
		if !answer.Echoed {
			return errors.New("report body submission did not echo the request key")
		}
		var receipt report.Receipt
		if err := json.Unmarshal(answer.Body, &receipt); err != nil {
			return err
		}
		refs.receipt = receipt
		return nil
	})
	call("ApplyRunReport", false, func() error { return client.ApplyRunReport(ctx, refs.steps, refs.step, refs.receipt.ID) })
	call("RunReport", true, func() error { _, err := client.RunReport(ctx, refs.steps, refs.step); return err })
	call("RunReportReceipt", true, func() error {
		_, err := client.RunReportReceipt(ctx, refs.steps, refs.step, refs.receipt.ID)
		return err
	})
	call("ImportTaskWorkflow", false, func() error {
		_, err := client.ImportTaskWorkflow(ctx, refs.imported, refs.importBody)
		return err
	})
	continuing := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")),
		[]byte(refs.imported+"/1/default/step/2/1")).String()
	step.Step, step.Role, step.Type, step.Agent = 2, "tester", "testing", "broker-continuing-tester"
	call("PutStep", false, func() error { return client.PutStep(ctx, refs.imported, continuing, stepWritten(step)) })
	call("ContinueTaskWorkflow", false, func() error {
		_, err := client.ContinueTaskWorkflow(ctx, refs.imported, refs.continuation)
		return err
	})
	call("IssueRow", true, func() error {
		var err error
		issue, err = client.IssueRow(ctx, refs.delivery)
		return err
	})
	call("ReadVerificationCloseState", true, func() error {
		state, err := client.ReadVerificationCloseState(ctx, refs.delivery, "")
		if err != nil {
			return err
		}
		if state.Issue != refs.delivery {
			return fmt.Errorf("verification close read named %s, want %s", state.Issue, refs.delivery)
		}
		if issue.Status == "done" {
			if state.State == "closed" && state.Disposition == "verified" && state.Verification == nil {
				return nil
			}
			return fmt.Errorf("verification close read after close answered %+v, want the verified receipt", state)
		}
		if state.State != "open" || state.Request != nil || state.Verification == nil || len(state.Verification.Deliveries) != 1 {
			return fmt.Errorf("verification close read answered %+v, want one open delivery before the close request", state)
		}
		delivery := state.Verification.Deliveries[0]
		if delivery.Repository != rigDeliveryRepository || delivery.PullRequest != 42 || delivery.MergeCommit != rigCommit ||
			delivery.HasResult == nil || !*delivery.HasResult || len(delivery.Checks) != 0 {
			return fmt.Errorf("verification delivery %+v, want %s#42 at %s with a covering result and no outstanding checks", delivery, rigDeliveryRepository, rigCommit)
		}
		return nil
	})
	call("RequestClose", false, func() error {
		closed, err := client.RequestClose(ctx, refs.delivery,
			dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: issue.LastSeq})
		if err == nil && closed.Outcome != "closed" {
			return fmt.Errorf("verified close answered %+v, want a newly closed issue", closed)
		}
		return err
	})
	call("ReadCloseState", true, func() error {
		closed, err := client.ReadCloseState(ctx, refs.delivery)
		if err == nil && (closed.State != "closed" || closed.Disposition != "verified") {
			return fmt.Errorf("the close state is %+v, want verified delivery", closed)
		}
		return err
	})
	call("FoldCloseSequence", true, func() error {
		sequence, revision, err := client.FoldCloseSequence(ctx, refs.delivery)
		if err == nil && (sequence != 0 || revision == 0) {
			return fmt.Errorf("verified close reports fold sequence %d at revision %d", sequence, revision)
		}
		return err
	})
	return writes
}

func holdsReply(replies []dispatch.Comment, session, text string) error {
	for _, reply := range replies {
		if reply.Author.Kind == "session" && reply.Author.ID == session && strings.Contains(reply.Body, text) {
			return nil
		}
	}
	return fmt.Errorf("the thread holds no reply of session %s with %q: %+v", session, text, replies)
}

func (r *dispatchBrokerRig) assertTokensOf(session string, write rigWrite) {
	r.t.Helper()
	for _, record := range write.records {
		if token := r.tokens[record.Token]; record.Scheme != "DPoP" || !token.Active || token.Session != session {
			r.t.Errorf("%s's %s sent %+v with a token of the session %q, active %t; want DPoP with an active token of %s",
				write.client, write.write, record, token.Session, token.Active, session)
		}
	}
}

func editedJSON(t *testing.T, raw []byte, edit func(map[string]any)) json.RawMessage {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	edit(object)
	edited, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

func jsonObjectWith(list any, key, value string) map[string]any {
	items, _ := list.([]any)
	for _, item := range items {
		if object, ok := item.(map[string]any); ok && object[key] == value {
			return object
		}
	}
	return map[string]any{}
}

func readSuppliedPlanProof(t *testing.T, client *http.Client, endpoint string, answer any) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK && answer != nil {
		if err := json.NewDecoder(response.Body).Decode(answer); err != nil {
			t.Fatal(err)
		}
	}
	return response.StatusCode
}

func servedSuppliedPlanRead(t *testing.T, client *http.Client, endpoint string) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %.300s", request.URL.Path, response.StatusCode, body)
	}
	return body
}

func servedSuppliedPlanPages(pages [][]byte) []byte {
	return append(append([]byte("[\n"), bytes.Join(pages, []byte(",\n"))...), "\n]\n"...)
}

type suppliedPlanCapture struct {
	files            map[string][]byte
	through, lastSeq int64
}

func (r *dispatchBrokerRig) captureSuppliedPlan(who string, client *http.Client, witness suppliedPlanWitness) suppliedPlanCapture {
	t := r.t
	t.Helper()
	issue, artifact := witness.issue, witness.artifact
	files := map[string][]byte{}
	issueBody := servedSuppliedPlanRead(t, client, r.url+"/api/v2/issues/"+issue)
	files["issue.json"] = issueBody
	var held struct {
		Status  string `json:"status"`
		LastSeq *int64 `json:"last_seq"`
	}
	if err := json.Unmarshal(issueBody, &held); err != nil || held.Status == "" || held.LastSeq == nil {
		t.Fatalf("%s's read of %s holds no status and last_seq: %v", who, issue, err)
	}
	const eventPageSize = 200
	var events []json.RawMessage
	var history []suppliedPlanIssueEvent
	var eventPages [][]byte
	var seq, lastEvent int64
	for {
		body := servedSuppliedPlanRead(t, client, fmt.Sprintf("%s/api/v1/issues/%s/events?after=%d&limit=%d", r.url, issue, seq, eventPageSize))
		eventPages = append(eventPages, body)
		var page []json.RawMessage
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("%s's events of %s are no list: %v", who, issue, err)
		}
		for _, item := range page {
			var event suppliedPlanIssueEvent
			if err := json.Unmarshal(item, &event); err != nil || event.Seq != seq+1 {
				t.Fatalf("%s's events of %s skip a sequence after %d: %v", who, issue, seq, err)
			}
			seq, lastEvent = event.Seq, max(lastEvent, event.ID)
			history = append(history, event)
		}
		events = append(events, page...)
		if len(page) < eventPageSize {
			break
		}
	}
	files["issue-events.json"] = servedSuppliedPlanPages(eventPages)
	if len(history) == 0 || history[0].Type != "issue.created" || history[0].ID <= 0 || seq < *held.LastSeq {
		t.Fatalf("%s's events of %s do not run from issue.created through last_seq %d", who, issue, *held.LastSeq)
	}
	created := history[0]
	workflowBody := servedSuppliedPlanRead(t, client, r.url+"/api/v2/issues/"+issue+"/workflow")
	files["workflow.json"] = workflowBody
	var workflow dispatch.WorkflowSnapshot
	if err := json.Unmarshal(workflowBody, &workflow); err != nil || workflow.Issue != issue || workflow.Plan == nil ||
		workflow.Plan.ID != witness.planID || workflow.Plan.ArtifactID == nil || *workflow.Plan.ArtifactID != artifact ||
		workflow.Plan.Version == nil || *workflow.Plan.Version != 1 {
		t.Fatalf("%s's workflow of %s does not name the supplied plan: %v", who, issue, err)
	}
	const logPageSize = 1000
	from := created.ID - 1
	through := from
	var issueLog []json.RawMessage
	var rows []suppliedPlanLogRow
	var logPages [][]byte
	var selection suppliedPlanLogEvent
	for {
		body := servedSuppliedPlanRead(t, client, fmt.Sprintf("%s/api/v2/events?after=%d&limit=%d", r.url, through, logPageSize))
		logPages = append(logPages, body)
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("%s's event log is no list: %v", who, err)
		}
		for _, item := range page.Items {
			var row suppliedPlanLogRow
			if err := json.Unmarshal(item, &row); err != nil || row.ID <= through {
				t.Fatalf("%s's event log is out of order after %d: %v", who, through, err)
			}
			through = row.ID
			var record struct {
				Issue string `json:"issue"`
			}
			if (row.IssueKey == nil || *row.IssueKey != issue) && (json.Unmarshal(row.Payload, &record) != nil || record.Issue != issue) {
				continue
			}
			issueLog = append(issueLog, item)
			rows = append(rows, row)
			if row.Type == "plan.recorded" {
				var event suppliedPlanLogEvent
				if err := json.Unmarshal(item, &event); err != nil {
					t.Fatal(err)
				}
				if event.Payload.Issue == issue && event.Payload.ID == witness.planID {
					selection = event
				}
			}
		}
		if len(page.Items) < logPageSize {
			break
		}
	}
	files["events-log.json"] = servedSuppliedPlanPages(logPages)
	if selection.ID == 0 || through < lastEvent {
		t.Fatalf("%s's event log after %d does not show the selection of %s by %s through the issue's last event", who, from, issue, witness.selector)
	}
	if err := witness.selectionHolds(selection); err != nil {
		t.Fatalf("%s's selection of %s: %v", who, issue, err)
	}
	if err := witness.logHolds(selection, rows); err != nil {
		t.Fatalf("%s's event log of %s: %v", who, issue, err)
	}
	if err := witness.logHolds(selection, suppliedPlanEarlyStep(t, issue, selection, rows)); err == nil {
		t.Fatalf("%s's event log of %s admits a positional step before its selection", who, issue)
	}
	if err := witness.logHolds(selection, suppliedPlanWithoutStep(rows, witness.step)); err == nil {
		t.Fatalf("%s's event log of %s admits a log with no positional step", who, issue)
	}
	if err := witness.closeHolds(held.Status, history, through); err != nil {
		t.Fatalf("%s's reads of %s: %v", who, issue, err)
	}
	if err := witness.closeHolds(held.Status, suppliedPlanWithoutClose(history), through); err == nil {
		t.Fatalf("%s's reads of %s admit its events with no issue.closed", who, issue)
	}
	if err := witness.closeHolds(held.Status, history, from); err == nil {
		t.Fatalf("%s's reads of %s admit an event log that stops before its close", who, issue)
	}
	documentBody := servedSuppliedPlanRead(t, client, r.url+"/api/v1/artifacts/"+artifact+"/versions/1?blocks=true&task-identities=true")
	files["plan-v1.json"] = documentBody
	version, graph, err := suppliedPlanDocumentGraph(issue, documentBody)
	if err != nil || version.Number != 1 || !sameSuppliedPlanGraph(graph, witness.graph) {
		t.Fatalf("%s's version 1 of the plan of %s is %s, want %s: %v",
			who, issue, suppliedPlanGraphText(graph), suppliedPlanGraphText(witness.graph), err)
	}
	var blocks struct {
		Blocks json.RawMessage `json:"blocks"`
	}
	if err := json.Unmarshal(documentBody, &blocks); err != nil {
		t.Fatal(err)
	}
	observed, err := json.MarshalIndent(map[string]any{
		"issue": json.RawMessage(issueBody), "workflow": json.RawMessage(workflowBody), "events": events, "log": issueLog,
		"log_from": from, "log_through": through, "issue_last_seq": *held.LastSeq,
		"supplied_artifact_id": artifact, "supplied_plan_blocks": blocks.Blocks,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	files["observed.json"] = observed
	return suppliedPlanCapture{files: files, through: through, lastSeq: *held.LastSeq}
}

func (r *dispatchBrokerRig) uploadSuppliedPlan(issue, text string) string {
	r.t.Helper()
	var upload struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.call(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", false, map[string]any{
		"name": "plan.md", "actor": rigSetupActor, "content": text,
	}, http.StatusCreated, &upload)
	if upload.Artifact.ID == "" {
		r.t.Fatalf("the supplied plan upload to %s did not return its artifact", issue)
	}
	r.call(http.MethodPatch, "/api/v1/issues/"+issue, true, map[string]any{
		"labels": []string{"legion"}, "status": "in_progress",
	}, http.StatusOK, nil)
	return upload.Artifact.ID
}

func (r *dispatchBrokerRig) roleDispatchClient(role *rigRole) *dispatch.HTTPClient {
	r.t.Helper()
	transport, err := composedRoleTransport(r.broker.URL, role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject, cipherclient.KeyDirVar: role.keyDir,
	}))
	if err != nil {
		r.t.Fatalf("the broker credential of %s: %v", role.session, err)
	}
	return dispatch.New(r.url, api.DaemonAPIVersion(), transport, dispatch.WritesAs(role.session))
}

func TestPrivateSuppliedPlanSelectionThroughTheBroker(t *testing.T) {
	t.Parallel()
	began := time.Now()
	r := newDispatchBrokerRigOn(t, 15*time.Minute, (*dispatchBrokerRig).setUp, dispatchBrokerRigSettings{
		dispatchEnv: []string{"DISPATCH_CREATE_HELD_PLAN_FIELDS=on"},
		broker: []ciphertest.Option{ciphertest.WithExchangeJobAccounts(
			rigPublicReaderAccount + "=public," + rigP + "=" + rigPublicReaderSession)},
	})
	t.Logf("the rig started in %s", time.Since(began).Round(time.Millisecond))
	ctx, issue := t.Context(), r.pIssue
	planText := func(issue string) string {
		input := "dispatch://" + issue + "/artifact/plan-md#b-i"
		return ":::plan_task{#i role=\"implementer\" merges=\"false\"}\nImplement the supplied widget.\n:::\n\n" +
			fmt.Sprintf(":::plan_task{#r role=\"reviewer\" needs=%q attests=%q}\nReview the supplied widget.\n:::\n", input, input)
	}
	expected := []suppliedPlanTask{
		{ID: "i", Role: "implementer", Needs: []string{}, Attests: []string{}, Merges: new(false)},
		{ID: "r", Role: "reviewer", Needs: []string{"i"}, Attests: []string{"i"}},
	}
	planTasks := []dispatch.WorkflowTask{
		{ID: "i", Role: "implementer", Type: "implementation", Merges: new(false)},
		{ID: "r", Role: "reviewer", Needs: []string{"i"}, Attests: []string{"i"}},
	}
	artifact := r.uploadSuppliedPlan(issue, planText(issue))
	direct := r.createIssue(rigP, "A supplied plan its architect selects with its own credential", "")
	directArtifact := r.uploadSuppliedPlan(direct, planText(direct))
	r.createProject(rigHiddenProject, "The rig's second private project")
	hiddenIssue := r.createIssue(rigHiddenProject, "An issue of a private project the public reader's grant leaves out", "")
	setVisibility := func(visibility string, projects ...string) {
		t.Helper()
		conn, err := pgx.Connect(ctx, r.dispatch.database)
		if err != nil {
			t.Fatal(err)
		}
		updated, err := conn.Exec(ctx, `update projects set visibility = $1 where key = any($2)`, visibility, projects)
		closeErr := conn.Close(ctx)
		if err != nil || closeErr != nil || updated.RowsAffected() != int64(len(projects)) {
			t.Fatalf("set the projects %v %s: %v %v", projects, visibility, err, closeErr)
		}
	}
	setVisibility("private", rigP, rigHiddenProject)
	architect := r.registeredRole("supplied-plan-architect")
	worker := r.registeredRole("supplied-plan-worker")
	reviewer := r.registeredRole("supplied-plan-reviewer")
	directWorker := r.registeredRole("supplied-plan-direct-worker")
	directReviewer := r.registeredRole("supplied-plan-direct-reviewer")
	subject, _ := r.daemonSubject()
	writer, transport := r.daemonClient(subject)
	reader := &http.Client{Transport: transport}
	outsider := &http.Client{Transport: cipherclient.NewTokenTransport(r.otherProjectBrokerClient(), http.DefaultTransport)}
	documentURL := func(artifact string) string {
		return r.url + "/api/v1/artifacts/" + artifact + "/versions/1?blocks=true&task-identities=true"
	}
	if status := readSuppliedPlanProof(t, outsider, documentURL(artifact), nil); status != http.StatusNotFound {
		t.Fatalf("a foreign broker credential could read the private plan: status %d", status)
	}
	if err := writer.PutRoleHolders(ctx, issue, []dispatch.RoleHolder{{Role: "architect", Session: architect.session}}); err != nil {
		t.Fatal(err)
	}
	empty, err := writer.WorkflowSnapshot(ctx, issue)
	if err != nil || empty.Plan != nil || len(empty.Attempts) != 0 {
		t.Fatalf("work already selected or held before registration: %v", err)
	}
	var supplied json.RawMessage
	if status := readSuppliedPlanProof(t, reader, documentURL(artifact), &supplied); status != http.StatusOK {
		t.Fatalf("the daemon could not read the supplied document before its selection (HTTP %d)", status)
	}
	unselected, graph, err := suppliedPlanDocumentGraph(issue, supplied)
	if err != nil || !sameSuppliedPlanGraph(graph, expected) {
		t.Fatalf("the supplied document before selection is %s, want %s: %v",
			suppliedPlanGraphText(graph), suppliedPlanGraphText(expected), err)
	}
	pinned := suppliedPlanDocumentKeys(unselected)
	if pinned["i"] == "" || pinned["r"] == "" || pinned["i"] == pinned["r"] {
		t.Fatalf("the supplied document pins no block key of its own to each task: %+v", pinned)
	}
	team, planID := uuid.NewString(), uuid.NewString()
	take := dispatch.TaskTake{TeamRun: team}
	refusedTake := func(what, issue, task string, revision int64, status int, code string) {
		t.Helper()
		_, err := writer.TakeTask(ctx, issue, task, dispatch.TaskTake{
			TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: revision,
		})
		refused, ok := errors.AsType[*dispatch.Error](err)
		if !ok || refused.Status != status || refused.Code != code {
			t.Fatalf("%s: taking %s of %s answered %v, want %d %s", what, task, issue, err, status, code)
		}
	}
	refusedTake("the early-work control", issue, pinned["i"], empty.Revision, http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	write := dispatch.TaskPlanWrite{
		Generation: 1, Source: "owner", Group: "owner", ArchitectSession: architect.session,
		PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 1}, Tasks: planTasks,
	}
	forged := write
	forged.ArchitectSession = worker.session
	if _, err := writer.PutTaskPlan(ctx, issue, planID, forged); err == nil {
		t.Fatal("the private issuer accepted a different architect")
	} else if refused, ok := errors.AsType[*dispatch.Error](err); !ok || refused.Status != http.StatusForbidden {
		t.Fatalf("the forged-architect control did not reach the authority fence: %v", err)
	}
	if _, err := writer.PutTaskPlan(ctx, issue, planID, write); err != nil {
		t.Fatal(err)
	}
	type eventPage struct {
		Items []json.RawMessage `json:"items"`
	}
	type selectionRead struct {
		event suppliedPlanLogEvent
		rows  []suppliedPlanLogRow
	}
	readLog := func(issue, planID string) selectionRead {
		const pageSize = 100
		read := selectionRead{}
		var after int64
		for {
			var page eventPage
			endpoint := fmt.Sprintf("%s/api/v2/events?after=%d&limit=%d", r.url, after, pageSize)
			if status := readSuppliedPlanProof(t, reader, endpoint, &page); status != http.StatusOK {
				t.Fatalf("the authenticated event log answered %d", status)
			}
			for _, item := range page.Items {
				var row suppliedPlanLogRow
				if err := json.Unmarshal(item, &row); err != nil {
					t.Fatal(err)
				}
				if row.ID <= after {
					t.Fatal("the authenticated event log returned unordered IDs")
				}
				after = row.ID
				owner, err := suppliedPlanLogIssue(row)
				if err != nil {
					t.Fatal(err)
				}
				if owner != issue {
					continue
				}
				if row.Type == "plan.recorded" {
					var event suppliedPlanLogEvent
					if err := json.Unmarshal(item, &event); err != nil {
						t.Fatal(err)
					}
					if event.Payload.ID == planID {
						read.event = event
					}
				}
				read.rows = append(read.rows, row)
			}
			if len(page.Items) < pageSize {
				return read
			}
		}
	}
	readDocument := func(issue, artifact string) json.RawMessage {
		t.Helper()
		var answer json.RawMessage
		if status := readSuppliedPlanProof(t, reader, documentURL(artifact), &answer); status != http.StatusOK {
			t.Fatalf("the separate document read did not return the supplied revision (HTTP %d)", status)
		}
		version, graph, err := suppliedPlanDocumentGraph(issue, answer)
		if err != nil || version.Number != 1 ||
			!strings.Contains(version.Markdown, "Implement the supplied widget.") ||
			!strings.Contains(version.Markdown, "Review the supplied widget.") {
			t.Fatalf("the separate document read did not return the supplied revision: %v", err)
		}
		if !sameSuppliedPlanGraph(graph, expected) {
			t.Fatalf("the pinned document's task graph %+v, want %+v", graph, expected)
		}
		return answer
	}
	witness := suppliedPlanWitness{
		issue: issue, artifact: artifact, planID: planID, selector: architect.session,
		writer: dispatch.DaemonSession(rigP), project: rigP, graph: expected,
	}
	event := testwait.Until(t, "the authenticated HTTP log to show the committed selection", func() (suppliedPlanLogEvent, bool) {
		read := readLog(issue, planID)
		return read.event, read.event.ID != 0
	})
	if err := witness.selectionHolds(event); err != nil {
		t.Fatalf("the relayed selection of %s: %v", issue, err)
	}
	var hidden eventPage
	eventURL := fmt.Sprintf("%s/api/v2/events?after=%d&before=%d", r.url, event.ID-1, event.ID+1)
	if status := readSuppliedPlanProof(t, outsider, eventURL, &hidden); status != http.StatusOK || len(hidden.Items) != 0 {
		t.Fatalf("a foreign broker credential could read the private selection (HTTP %d)", status)
	}
	originalDocument := readDocument(issue, artifact)
	t.Run("a changed or dropped role, edge or merge is another graph in either view", func(t *testing.T) {
		for _, change := range []struct {
			task, attribute, value string
			omit                   bool
		}{
			{task: "r", attribute: "role", value: "implementer"},
			{task: "r", attribute: "needs"},
			{task: "r", attribute: "attests", value: "r"},
			{task: "i", attribute: "merges", value: "true"},
			{task: "i", attribute: "merges", omit: true},
		} {
			what := fmt.Sprintf("%s %s=%q", change.task, change.attribute, change.value)
			if change.omit {
				what = fmt.Sprintf("%s without its %s", change.task, change.attribute)
			}
			document := editedJSON(t, originalDocument, func(version map[string]any) {
				block := jsonObjectWith(version["blocks"], "id", change.task)
				attributes, _ := block["attributes"].([]any)
				if change.omit {
					block["attributes"] = slices.DeleteFunc(attributes, func(item any) bool {
						held, _ := item.(map[string]any)
						return held["name"] == change.attribute
					})
					return
				}
				attribute := jsonObjectWith(attributes, "name", change.attribute)
				if len(attribute) == 0 {
					block["attributes"] = append(attributes, map[string]any{"name": change.attribute, "value": change.value, "kind": "string"})
				}
				attribute["value"] = change.value
			})
			if _, graph, err := suppliedPlanDocumentGraph(issue, document); err != nil || sameSuppliedPlanGraph(graph, expected) {
				t.Errorf("the document with %s still reads as the expected graph (%v)", what, err)
			}
			served, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			var changed suppliedPlanLogEvent
			if err := json.Unmarshal(editedJSON(t, served, func(row map[string]any) {
				payload, _ := row["payload"].(map[string]any)
				task := jsonObjectWith(payload["tasks"], "id", change.task)
				switch {
				case change.omit:
					delete(task, change.attribute)
				case change.attribute == "role":
					task["role"] = change.value
				case change.attribute == "merges":
					task["merges"] = change.value == "true"
				default:
					task[change.attribute] = strings.Fields(change.value)
				}
			}), &changed); err != nil {
				t.Fatal(err)
			}
			if sameSuppliedPlanGraph(suppliedPlanEventGraph(changed), expected) {
				t.Errorf("the event with %s still reads as the expected graph", what)
			}
			if err := witness.selectionHolds(changed); err == nil {
				t.Errorf("the relayed selection with %s still holds", what)
			}
		}
	})
	view, err := writer.WorkflowSnapshot(ctx, issue)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[0].ID != "i" || !view.Tasks[0].Ready ||
		view.Tasks[1].ID != "r" || view.Tasks[1].Ready {
		t.Fatalf("the plan did not make its selected task ready: %v", err)
	}
	if view.Tasks[0].Key != pinned["i"] || view.Tasks[1].Key != pinned["r"] {
		t.Fatalf("the selected tasks hold the keys %q and %q, want the document's own block keys %q and %q",
			view.Tasks[0].Key, view.Tasks[1].Key, pinned["i"], pinned["r"])
	}
	take.RequestID, take.ReadinessRevision = uuid.NewString(), view.Tasks[0].ReadinessRevision
	grant, err := writer.TakeTask(ctx, issue, view.Tasks[0].Key, take)
	if err != nil || grant.Attempt == "" {
		t.Fatalf("take work after selection: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, issue)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[0].ID != "i" {
		t.Fatalf("read the attempt before launching it: %v", err)
	}
	refusedTake("the out-of-order review control", issue, pinned["r"], view.Tasks[1].ReadinessRevision,
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	implementBinding := report.Binding{
		TeamRun: team, BindingID: uuid.NewString(), Session: worker.session,
		ReadinessRevision: view.Tasks[0].ReadinessRevision, Revision: rigCommit,
	}
	if _, err := writer.ConfirmTaskLaunch(ctx, issue, grant.Attempt, 1, implementBinding); err != nil {
		t.Fatal(err)
	}
	view, err = writer.WorkflowSnapshot(ctx, issue)
	first := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == grant.Attempt })
	if err != nil || first < 0 {
		t.Fatalf("read the exact first start: %v", err)
	}
	start := view.Attempts[first]
	if len(view.Attempts) != 1 || start.PlanID != planID || start.PlanVersion != 1 || start.StartedAt == nil ||
		!start.StartedAt.After(event.CreatedAt) || len(start.Launches) != 1 {
		t.Fatal("the first start was not ordered after selection of the exact supplied version")
	}
	stepID := uuid.NewString()
	if err := writer.PutStep(ctx, issue, stepID, stepWritten(record.StepRecord{
		Task: "i", Step: 1, Kind: "step", Role: "implementer", Type: "implementation",
		Agent: "supplied-plan-implementer", Generation: 1, StartedAt: start.StartedAt,
	})); err != nil {
		t.Fatalf("record the actual positional implementation start: %v", err)
	}
	receipt, err := writer.SubmitRunReport(ctx, issue, start.ID, report.Submission{
		Launch: 1, BindingID: implementBinding.BindingID, Session: worker.session,
		Facts: report.Facts{Summary: "Implemented the supplied widget.", Commit: rigCommit, Body: `{}`},
	})
	if err != nil || receipt.Status != report.Accepted || !receipt.ForLaunch(issue, start.ID, 1, worker.session) {
		t.Fatalf("Dispatch did not accept the exact implementation report: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, issue)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[1].ID != "r" || !view.Tasks[1].Ready {
		t.Fatalf("the accepted report did not make its reviewer ready: %v", err)
	}
	take.RequestID, take.ReadinessRevision = uuid.NewString(), view.Tasks[1].ReadinessRevision
	reviewGrant, err := writer.TakeTask(ctx, issue, view.Tasks[1].Key, take)
	if err != nil || reviewGrant.Attempt == "" {
		t.Fatalf("take the dependent review: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, issue)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[1].ID != "r" {
		t.Fatalf("read the review before launching it: %v", err)
	}
	reviewBinding := report.Binding{
		TeamRun: team, BindingID: uuid.NewString(), Session: reviewer.session,
		ReadinessRevision: view.Tasks[1].ReadinessRevision, Revision: rigCommit,
	}
	if _, err := writer.ConfirmTaskLaunch(ctx, issue, reviewGrant.Attempt, 1, reviewBinding); err != nil {
		t.Fatalf("confirm the dependent review launch: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, issue)
	if err != nil || len(view.Attempts) != 2 {
		t.Fatalf("read both exact launched attempts: %v", err)
	}
	first = slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == start.ID })
	second := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == reviewGrant.Attempt })
	if first < 0 || second < 0 {
		t.Fatal("the workflow snapshot omitted the implementation or review attempt")
	}
	start, review := view.Attempts[first], view.Attempts[second]
	if start.Report == nil || start.Report.ID != receipt.ID || start.Report.ReceivedAt == nil ||
		start.StartedAt == nil || !start.Report.ReceivedAt.After(*start.StartedAt) ||
		review.PlanID != planID || review.PlanVersion != 1 || review.StartedAt == nil ||
		!review.StartedAt.After(*start.Report.ReceivedAt) || len(review.Launches) != 1 ||
		!slices.Equal(review.Inputs, []dispatch.WorkflowInput{{Attempt: start.ID, Attests: true}}) {
		t.Fatal("the review did not start on the supplied version after the exact report with its implementation as input")
	}
	reviewed := func(issue string, attempt dispatch.WorkflowAttempt, binding report.Binding) report.Receipt {
		t.Helper()
		receipt, err := writer.SubmitRunReport(ctx, issue, attempt.ID, report.Submission{
			Launch: 1, BindingID: binding.BindingID, Session: binding.Session,
			Facts: report.Facts{Summary: "Reviewed the supplied widget.", Verdict: "pass", Commit: rigCommit, Body: `{}`},
		})
		if err != nil || receipt.Status != report.Accepted || !receipt.ForLaunch(issue, attempt.ID, 1, binding.Session) {
			t.Fatalf("Dispatch did not accept the review report of %s: %v", issue, err)
		}
		return receipt
	}
	reviewReceipt := reviewed(issue, review, reviewBinding)
	sealed := witness
	sealed.receipt, sealed.run, sealed.step, sealed.task, sealed.started = receipt.ID, start.ID, stepID, "i", start.StartedAt
	rows := testwait.Until(t, "the sealed log to show the accepted report and positional start", func() ([]suppliedPlanLogRow, bool) {
		read := readLog(issue, planID)
		return read.rows, read.event.ID == event.ID && !errors.Is(sealed.logHolds(event, read.rows), errSuppliedPlanLogIncomplete)
	})
	if err := sealed.logHolds(event, rows); err != nil {
		t.Fatalf("the relayed event log of %s: %v", issue, err)
	}
	if err := sealed.logHolds(event, suppliedPlanEarlyStep(t, issue, event, rows)); err == nil {
		t.Fatalf("the relayed event log of %s admits a positional step before its selection", issue)
	}
	planRow, stepRow := suppliedPlanLogRow{}, suppliedPlanLogRow{}
	for _, row := range rows {
		if row.Type == "plan.recorded" && row.ID == event.ID {
			planRow = row
		}
		if row.Type == "step.recorded" {
			var step suppliedPlanStepRecord
			if err := json.Unmarshal(row.Payload, &step); err != nil {
				t.Fatal(err)
			}
			if step.ID == stepID {
				stepRow = row
			}
		}
	}
	if planRow.ID != event.ID || stepRow.ID == 0 {
		t.Fatalf("the sealed log of %s holds no served selection and positional step row: %+v %+v", issue, planRow, stepRow)
	}
	t.Run("a log row's owner comes from its record", func(t *testing.T) {
		other := r.pDaemon
		for _, served := range []suppliedPlanLogRow{planRow, stepRow} {
			if owner, err := suppliedPlanLogIssue(served); err != nil || owner != issue {
				t.Errorf("the served %s %d belongs to %q (%v), want %s", served.Type, served.ID, owner, err, issue)
			}
			unkeyed := served
			unkeyed.IssueKey = nil
			if owner, err := suppliedPlanLogIssue(unkeyed); err != nil || owner != issue {
				t.Errorf("the served %s %d with a null issue_key belongs to %q (%v), want %s", served.Type, served.ID, owner, err, issue)
			}
			conflicting := served
			conflicting.IssueKey = &other
			if owner, err := suppliedPlanLogIssue(conflicting); err == nil {
				t.Errorf("the served %s %d with the issue_key %s read as %q, want an error", served.Type, served.ID, other, owner)
			}
			moved := unkeyed
			moved.Payload = editedJSON(t, served.Payload, func(payload map[string]any) { payload["issue"] = other })
			if owner, err := suppliedPlanLogIssue(moved); err != nil || owner == issue {
				t.Errorf("the served %s %d with the payload issue %s belongs to %q (%v), want another issue", served.Type, served.ID, other, owner, err)
			}
		}
	})
	public := r.publicReaderClient()
	publicMe := servedSuppliedPlanRead(t, public, r.url+"/api/v2/me")
	var me struct {
		Kind         string  `json:"kind"`
		Person       *string `json:"person"`
		Session      *string `json:"session"`
		Service      *string `json:"service"`
		ProjectScope *string `json:"project_scope"`
	}
	if err := json.Unmarshal(publicMe, &me); err != nil || me.Kind != "agent" || me.Person != nil ||
		me.Session == nil || *me.Session != rigPublicReaderSession || me.Service == nil || *me.Service != rigPublicReaderAccount ||
		me.ProjectScope == nil || *me.ProjectScope != "public" {
		t.Fatalf("Dispatch does not take the public reader for a public-scope job with no person: %v", err)
	}
	if err := writer.PutRoleHolders(ctx, direct, []dispatch.RoleHolder{{Role: "architect", Session: architect.session}}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := writer.WorkflowSnapshot(ctx, direct)
	if err != nil || snapshot.Plan != nil || snapshot.PlanTask == nil {
		t.Fatalf("the direct issue has no plan task to hold: %v", err)
	}
	directTeam, directPlan := uuid.NewString(), uuid.NewString()
	if held, err := writer.TakeTask(ctx, direct, "@plan", dispatch.TaskTake{
		TeamRun: directTeam, RequestID: uuid.NewString(), ReadinessRevision: snapshot.PlanTask.ReadinessRevision,
	}); err != nil || held.Attempt == "" {
		t.Fatalf("the daemon did not take the direct issue's plan task: %v", err)
	}
	if _, err := r.roleDispatchClient(architect).PutTaskPlan(ctx, direct, directPlan, dispatch.TaskPlanWrite{
		Generation: 1, Source: "owner", Group: "owner",
		PlanDocument: &dispatch.PlanDocument{ArtifactID: directArtifact, Version: 1}, Tasks: planTasks,
	}); err != nil {
		t.Fatalf("the architect did not select the plan with its own credential: %v", err)
	}
	directEvent := testwait.Until(t, "the authenticated HTTP log to show the architect's own selection", func() (suppliedPlanLogEvent, bool) {
		read := readLog(direct, directPlan)
		return read.event, read.event.ID != 0
	})
	directWitness := suppliedPlanWitness{
		issue: direct, artifact: directArtifact, planID: directPlan, selector: architect.session,
		writer: architect.session, project: rigP, graph: expected,
	}
	if err := directWitness.selectionHolds(directEvent); err != nil {
		t.Fatalf("the architect's own selection of %s: %v", direct, err)
	}
	directDocument := readDocument(direct, directArtifact)
	view, err = writer.WorkflowSnapshot(ctx, direct)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[0].ID != "i" || !view.Tasks[0].Ready {
		t.Fatalf("the architect's plan did not make its first task ready: %v", err)
	}
	directGrant, err := writer.TakeTask(ctx, direct, view.Tasks[0].Key, dispatch.TaskTake{
		TeamRun: directTeam, RequestID: uuid.NewString(), ReadinessRevision: view.Tasks[0].ReadinessRevision,
	})
	if err != nil || directGrant.Attempt == "" {
		t.Fatalf("take the direct issue's work after selection: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, direct)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[0].ID != "i" {
		t.Fatalf("read the direct attempt before launching it: %v", err)
	}
	directLaunch := report.Binding{
		TeamRun: directTeam, BindingID: uuid.NewString(), Session: directWorker.session,
		ReadinessRevision: view.Tasks[0].ReadinessRevision, Revision: rigCommit,
	}
	if _, err := writer.ConfirmTaskLaunch(ctx, direct, directGrant.Attempt, 1, directLaunch); err != nil {
		t.Fatalf("confirm the direct issue's first launch: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, direct)
	first = slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == directGrant.Attempt })
	if err != nil || first < 0 {
		t.Fatalf("read the direct issue's first start: %v", err)
	}
	directStart := view.Attempts[first]
	if directStart.PlanID != directPlan || directStart.PlanVersion != 1 || directStart.StartedAt == nil ||
		!directStart.StartedAt.After(directEvent.CreatedAt) || len(directStart.Launches) != 1 {
		t.Fatal("the direct issue's first start was not ordered after the architect's selection of the exact supplied version")
	}
	directStepID := uuid.NewString()
	if err := writer.PutStep(ctx, direct, directStepID, stepWritten(record.StepRecord{
		Task: "i", Step: 1, Kind: "step", Role: "implementer", Type: "implementation",
		Agent: "supplied-plan-implementer", Generation: 1, StartedAt: directStart.StartedAt,
	})); err != nil {
		t.Fatalf("record the direct issue's positional implementation start: %v", err)
	}
	directWitness.step, directWitness.task, directWitness.started = directStepID, "i", directStart.StartedAt
	directRows := testwait.Until(t, "the direct log to show the positional start", func() ([]suppliedPlanLogRow, bool) {
		read := readLog(direct, directPlan)
		return read.rows, read.event.ID == directEvent.ID &&
			!errors.Is(directWitness.logHolds(directEvent, read.rows), errSuppliedPlanLogIncomplete)
	})
	if err := directWitness.logHolds(directEvent, directRows); err != nil {
		t.Fatalf("the direct event log of %s: %v", direct, err)
	}
	if err := directWitness.logHolds(directEvent, suppliedPlanEarlyStep(t, direct, directEvent, directRows)); err == nil {
		t.Fatalf("the direct event log of %s admits a positional step before its selection", direct)
	}
	if err := directWitness.logHolds(directEvent, suppliedPlanWithoutStep(directRows, directStepID)); err == nil {
		t.Fatalf("the direct event log of %s admits a log with no positional step", direct)
	}
	directReceipt, err := writer.SubmitRunReport(ctx, direct, directStart.ID, report.Submission{
		Launch: 1, BindingID: directLaunch.BindingID, Session: directWorker.session,
		Facts: report.Facts{Summary: "Implemented the supplied widget.", Commit: rigCommit, Body: `{}`},
	})
	if err != nil || directReceipt.Status != report.Accepted || !directReceipt.ForLaunch(direct, directStart.ID, 1, directWorker.session) {
		t.Fatalf("Dispatch did not accept the direct issue's implementation report: %v", err)
	}
	directWitness.receipt, directWitness.run = directReceipt.ID, directStart.ID
	view, err = writer.WorkflowSnapshot(ctx, direct)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[1].ID != "r" || !view.Tasks[1].Ready {
		t.Fatalf("the direct issue's accepted report did not make its reviewer ready: %v", err)
	}
	directReviewGrant, err := writer.TakeTask(ctx, direct, view.Tasks[1].Key, dispatch.TaskTake{
		TeamRun: directTeam, RequestID: uuid.NewString(), ReadinessRevision: view.Tasks[1].ReadinessRevision,
	})
	if err != nil || directReviewGrant.Attempt == "" {
		t.Fatalf("take the direct issue's review: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, direct)
	if err != nil || len(view.Tasks) != 2 || view.Tasks[1].ID != "r" {
		t.Fatalf("read the direct issue's review before launching it: %v", err)
	}
	directReviewBinding := report.Binding{
		TeamRun: directTeam, BindingID: uuid.NewString(), Session: directReviewer.session,
		ReadinessRevision: view.Tasks[1].ReadinessRevision, Revision: rigCommit,
	}
	if _, err := writer.ConfirmTaskLaunch(ctx, direct, directReviewGrant.Attempt, 1, directReviewBinding); err != nil {
		t.Fatalf("confirm the direct issue's review launch: %v", err)
	}
	view, err = writer.WorkflowSnapshot(ctx, direct)
	second = slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == directReviewGrant.Attempt })
	if err != nil || second < 0 {
		t.Fatalf("read the direct issue's review start: %v", err)
	}
	directReviewReceipt := reviewed(direct, view.Attempts[second], directReviewBinding)
	recordScratchProtectedMergesIn(t, r.dispatch.database, rigDeliveryRepository, rigDeliveryRepositoryID,
		scratchProtectedMerge{issue: issue}, scratchProtectedMerge{issue: direct})
	closes := map[string]dispatch.CloseRecord{}
	for _, key := range []string{issue, direct} {
		row, err := writer.IssueRow(ctx, key)
		if err != nil {
			t.Fatalf("read %s before its close: %v", key, err)
		}
		closed, err := writer.RequestClose(ctx, key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: row.LastSeq})
		if err != nil || closed.Outcome != "closed" {
			state, stateErr := writer.ReadCloseState(ctx, key)
			t.Fatalf("the daemon's verified close of %s answered %+v (%v); its close state is %+v (%v)", key, closed, err, state, stateErr)
		}
		state, err := writer.ReadCloseState(ctx, key)
		if err != nil || state.State != "closed" || state.Disposition != "verified" {
			t.Fatalf("the close state of %s is %+v, want closed verified: %v", key, state, err)
		}
		closes[key] = closed
	}
	for _, refused := range []string{r.url + "/api/v2/issues/" + issue, documentURL(artifact)} {
		if status := readSuppliedPlanProof(t, public, refused, nil); status != http.StatusNotFound {
			t.Fatalf("the public-scope reader could read %s of the private project %s: status %d", refused, rigP, status)
		}
	}
	setVisibility("public", rigP)
	senderReads, publicReads := map[string]map[string][]byte{}, map[string]map[string][]byte{}
	for _, arm := range []suppliedPlanWitness{sealed, directWitness} {
		sender := r.captureSuppliedPlan("the authenticated reader", reader, arm)
		seen := r.captureSuppliedPlan("the public reader", public, arm)
		if seen.through < sender.through || seen.lastSeq < sender.lastSeq {
			t.Fatalf("the public reader's reads of %s end at event %d and issue sequence %d, before the authenticated reader's event %d and issue sequence %d",
				arm.issue, seen.through, seen.lastSeq, sender.through, sender.lastSeq)
		}
		if bytes.Contains(seen.files["events-log.json"], []byte(hiddenIssue)) {
			t.Fatalf("the public reader's event log names %s of the second private project", hiddenIssue)
		}
		senderReads[arm.issue], publicReads[arm.issue] = sender.files, seen.files
	}
	if status := readSuppliedPlanProof(t, public, r.url+"/api/v2/issues/"+hiddenIssue, nil); status != http.StatusNotFound {
		t.Fatalf("the public reader could read %s of the second private project: status %d", hiddenIssue, status)
	}
	attemptProof := func(attempt dispatch.WorkflowAttempt) map[string]any {
		return map[string]any{"id": attempt.ID, "task": attempt.Task, "task_key": attempt.TaskKey,
			"plan_id": attempt.PlanID, "plan_version": attempt.PlanVersion, "started_at": attempt.StartedAt, "inputs": attempt.Inputs}
	}
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		evidence, err := json.MarshalIndent(map[string]any{
			"event": event, "document": originalDocument, "events": rows,
			"first_start": attemptProof(start), "review_start": attemptProof(review),
			"implementation_report": map[string]any{"id": start.Report.ID, "run": start.Report.Run,
				"status": start.Report.Status, "received_at": start.Report.ReceivedAt},
			"review_report": reviewReceipt, "close": closes[issue],
			"direct": map[string]any{"issue": direct, "plan_id": directPlan, "event": directEvent,
				"document": directDocument, "first_start": attemptProof(directStart),
				"implementation_report": directReceipt, "review_report": directReviewReceipt, "close": closes[direct]},
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "supplied-plan-selection.json"), evidence, 0o600); err != nil {
			t.Fatal(err)
		}
		for who, reads := range map[string]map[string]map[string][]byte{"public-reader": publicReads, "sender": senderReads} {
			for key, files := range reads {
				if err := os.MkdirAll(filepath.Join(dir, who, key), 0o755); err != nil {
					t.Fatal(err)
				}
				for name, body := range files {
					if err := os.WriteFile(filepath.Join(dir, who, key, name), body, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "public-reader", "me.json"), publicMe, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("the proof ran in %s", time.Since(began).Round(time.Millisecond))
}

func TestARoleWritesEveryKindWithItsOwnToken(t *testing.T) {
	t.Parallel()
	r := newDispatchBrokerRig(t, 15*time.Minute)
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
	boot := r.during(func() { daemonClient, _ = r.daemonClient(subject) })
	r.listener.replace(listenerwire.SessionSuccessors{
		SessionID: rigReplacedSession, Principal: r.daemonPrincipal(boot), Successors: []string{dispatch.DaemonSession(rigP)},
	})
	direct, directTarget, directAttempt := r.directPost(rigReplacedSession)

	var withP []rigWrite
	withP = append(withP, r.commandScript(role, env, "P", refs, r.directMessage(role.session),
		commandCall{"comment on " + r.qIssue, []string{"comment", "--issue", r.qIssue,
			"--body", "The P run's comment through the dispatch command, on an issue of " + rigQ + "."}},
		commandCall{"issue blocker add --blocked-by " + r.qIssue, []string{"issue", "blocker", "add", "--issue", r.pIssue, "--blocked-by", r.qIssue}},
		commandCall{"issue-update --title of " + r.qIssue, []string{"issue-update", "--issue", r.qIssue,
			"--title", "An issue of the other project, retitled by a role of " + rigP}},
	)...)
	withP = append(withP, r.pluginScript(clients, role, "P", refs, role.session)...)
	daemon := &daemonRefs{edited: refs.documents["plugin"], ask: refs.asks["plugin"], session: role.session,
		projectEvent: projectEvent, foreignEvent: foreignEvents[0].ID,
		replier: dispatch.DaemonSession(rigP), message: message, messageAttempt: messageAttempt,
		comment: comment, mention: mention, mentionAttempt: mentionAttempt,
		direct: direct, directTarget: directTarget, directAttempt: directAttempt}
	withP = append(withP, r.daemonScript(daemonClient, "P", daemon, since)...)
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
	report.say("The role %s writes on %s and on %s of project %s. The daemon's client exercises every exported method on project %s's objects, including task custody, launch execution, waits, run reports, import and verified close. The control repeats the calls with the token of %s, which proves the non-daemon session %s. The tables record each request, its active DPoP token and its result.", role.session, r.pIssue, r.qIssue, rigQ, rigP, rigQ, other.session)
	report.say("The control's OutageJoin, OutageEnd and PostRoleFailure are refused 403 PROJECT_SCOPE: each project's outage endpoint, and the role-failures route of each issue, takes that project's token.")
	report.say("PostNoticeComment sends raw marker-bearing text and bounded artifact-refusal metadata through the notice route. The own-project daemon succeeds; the control is refused 403 NOTICE_DAEMON_REQUIRED because its token proves %s, which is no daemon's session.", other.session)
	report.say("The rank-cue reads use the daemon's broker credential: ProjectEvent reads %s's real project.updated, event %d; IssueEvent on %s reads the foreign issue's event %d. Both fixtures were written by the privileged setup.", rigP, projectEvent, r.qIssue, foreignEvents[0].ID)
	report.say("The daemon's script replies as %s, the session its broker token proves: to attempt %d of the person's message %s to the role %s on %s and to attempt %d of the mention of that role in the person's comment %s there, each of which Dispatch recorded for that session, since the rig's listener names it the role's holder; in that comment's thread; on the thread of the plugin's ask %s; and, at the direct-reply route, to attempt %d of the person's direct post %s to %s, a session the rig's listener names replaced by %s.", daemon.replier, daemon.messageAttempt, daemon.message, rigDaemonRole, r.pDaemon, daemon.mentionAttempt, daemon.comment, daemon.ask, daemon.directAttempt, daemon.direct, rigReplacedSession, daemon.replier)
	report.say("The verified-close fixture has a passing default-branch check at %s in %s. The own-project daemon closes it as verified; the control is refused 403 CLOSE_CALLER_FORBIDDEN. Task workflow writes and report writes under the control are refused 403 RUN_REPORT_FORBIDDEN; task plan selection is refused STEP_WRITER and checked admission STATUS_WRITE_NOT_PERMITTED.", rigCommit, rigDeliveryRepository)
	report.say("HandBackTaskRelease is the act of an outside team: the daemon takes the handback task of %s for the team of its other issue %s, and gives it back open before the launch it reserved was confirmed. Under the control the take and the hand back are refused 403 RUN_REPORT_FORBIDDEN.", daemon.tasks.issue, daemon.tasks.outside)
	report.writes("With the tokens of "+rigP, withP, time.Time{})
	report.writes("The control: the same script with tokens of "+rigQ, withQ, time.Time{})
	report.writes("The control's conversation file in another session's conversation", []rigWrite{scoped}, time.Time{})
	report.write("k4")

	daemonReads := map[string]string{
		"ProjectEvent":               fmt.Sprintf("/api/v2/events?after=%d&limit=1", projectEvent-1),
		"IssueEvent on " + r.qIssue:  fmt.Sprintf("/api/v2/issues/%s/events?ids=%d", r.qIssue, foreignEvents[0].ID),
		"ReadVerificationCloseState": fmt.Sprintf("/api/v2/issues/%s/close?verification=all", daemon.tasks.delivery),
	}
	for _, write := range withP {
		session := role.session
		if write.client == "the daemon's client" {
			session = dispatch.DaemonSession(rigP)
		} else if len(write.mutations()) == 0 {
			t.Errorf("with the token of %s, %s's %s = %s, and the proxy recorded no write (%+v); want it sent to Dispatch and accepted", rigP, write.client, write.write, write.outcome, write.records)
		}
		r.assertTokensOf(session, write)
		bad := !write.ok
		for _, record := range write.records {
			bad = bad || record.Status/100 != 2
		}
		if bad {
			t.Errorf("with the token of %s, %s's %s = %s; the proxy recorded %+v: every row of the P table must be 2xx, and this one is a defect to report", rigP, write.client, write.write, write.outcome, write.records)
		}
		if route, tracked := daemonReads[write.write]; tracked && write.client == "the daemon's client" {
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
	daemonOnly := fmt.Sprintf("only a Legion daemon's session writes it, and %s is none", other.session)
	notItsSession := fmt.Sprintf("the reply names the session %s, and the token proves %s", daemon.replier, other.session)
	refusedRows := map[string]struct{ code, rule string }{
		"PutStep":              {steprecord.CodeWriter, daemonOnly},
		"PutStepRating":        {steprecord.CodeWriter, daemonOnly},
		"PutStepExperiment":    {steprecord.CodeWriter, daemonOnly},
		"PutStepCommits":       {steprecord.CodeWriter, daemonOnly},
		"PutPlan":              {steprecord.CodeWriter, daemonOnly},
		"PutAttestation":       {steprecord.CodeWriter, daemonOnly},
		"PutDesignGates":       {steprecord.CodeWriter, fmt.Sprintf("only %s's own proven daemon writes the design gates of %s's issues, and %s is no daemon's session", rigP, rigP, other.session)},
		"PutRoleHolders":       {"ROLE_HOLDER_FORBIDDEN", daemonOnly},
		"PutProjectController": {"ROLE_HOLDER_FORBIDDEN", fmt.Sprintf("only %s's daemon or a person may clear %s's controller, and %s is neither", rigP, rigP, other.session)},
		"ReplyOnAsk":           {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyInThread":        {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyToMessage":       {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyToComment":       {"ACTOR_SESSION_MISMATCH", notItsSession},
		"ReplyToDirectPost":    {"ACTOR_SESSION_MISMATCH", notItsSession},
		"OutageJoin":           {"PROJECT_SCOPE", fmt.Sprintf("%s's outage route takes a token of %s alone, and %s's names %s", rigP, rigP, other.session, rigQ)},
		"OutageEnd":            {"PROJECT_SCOPE", fmt.Sprintf("%s's outage route takes a token of %s alone, and %s's names %s", rigP, rigP, other.session, rigQ)},
		"PostRoleFailure":      {"PROJECT_SCOPE", fmt.Sprintf("the role-failures route of a %s issue takes a token of %s alone, and %s's names %s", rigP, rigP, other.session, rigQ)},
		"PostNoticeComment":    {"NOTICE_DAEMON_REQUIRED", fmt.Sprintf("the notice route takes only the proven daemon of the issue's project, and %s is no daemon's session", other.session)},
		"CheckIssueAdmission":  {"STATUS_WRITE_NOT_PERMITTED", "only the issue's own proven daemon can check admission"},
		"PutTaskPlan":          {steprecord.CodeWriter, "only the issue's own proven daemon can select its task-form plan"},
		"RequestClose":         {"CLOSE_CALLER_FORBIDDEN", "only the issue's own proven daemon or a person can request verified close"},
	}
	for _, name := range []string{
		"TakeTask", "ConfirmTaskLaunch", "CloseTaskRelease", "OpenTaskRelease", "HandBackTaskRelease", "PutTaskLaunchExecution",
		"DeclareTaskWait", "DeclareTaskWaitBody", "EndTaskWait", "EndTaskCheckoutMismatch", "BindReportLaunch", "RetireReportLaunch", "SealReportLaunch",
		"CancelReportLaunch", "SubmitRunReport", "SubmitRunReportBody", "ApplyRunReport", "ReturnRunReport",
		"CheckPreparedPull", "ImportTaskWorkflow", "ContinueTaskWorkflow",
	} {
		refusedRows[name] = struct{ code, rule string }{
			"RUN_REPORT_FORBIDDEN", "the token proves neither this project's daemon nor this launch's bound worker",
		}
	}
	r.assertTokensOf(other.session, scoped)
	for _, write := range withQ {
		r.assertTokensOf(other.session, write)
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

const proxyLifetime = 420 * time.Second

func proxyTradeBound(wall time.Duration) float64 {
	return 1 + wall.Seconds()/(proxyLifetime/2-proxyHalfLifeSlack).Seconds()
}

const proxyHalfLifeSlack = time.Second / 2

const proxyReads = 480 * time.Second

const proxyPace = 100 * time.Millisecond

var proxyExitPattern = regexp.MustCompile(`^dispatch proxy: (\d+) requests, (\d+) trades, (\d+) after BROKER_TOKEN_NOT_ACTIVE$`)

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
	for i := range 30 {
		r.call(http.MethodPost, "/api/v1/issues", false, map[string]any{
			"project": rigP, "title": fmt.Sprintf("Issue %d of the pages the proxy's client reads", i+1),
			"actor": rigSetupActor, "force": true,
		}, http.StatusCreated, nil)
	}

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
	run := r.commandIntrospecting(mark, testwait.Span(proxyReads+testwait.DefaultSpan), role, env, "proxy", "--socket", testtmp.Socket(t, "d.sock"), "--", python, client)
	wall := time.Since(start)
	after := r.proxy.since(t, mark)

	var got proxyClientRun
	if written, err := os.ReadFile(filepath.Join(clientDir, "output.json")); err != nil {
		t.Errorf("the client wrote no output.json (%v); the proxy run = %s", err, run.outcome())
	} else if err := json.Unmarshal(written, &got); err != nil {
		t.Errorf("decode the client's output.json: %v", err)
	}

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
