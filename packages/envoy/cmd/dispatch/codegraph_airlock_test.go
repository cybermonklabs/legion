package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	airlockTestProfile   = "EXAMPLE_SCHEDULER_GITHUB_READ"
	airlockTestProfileB  = "EXAMPLE_PARTNER_GITHUB_READ"
	airlockTestProfiles  = "example=" + airlockTestProfile + ",partner=" + airlockTestProfileB
	airlockTestService   = "example-scheduler"
	airlockTestAPIHost   = "localhost"
	airlockTestGitHost   = "github.com"
	airlockTestListed    = "github.com/example/sandbox"
	airlockTestHidden    = "github.com/example/hidden"
	airlockTestPublic    = "github.com/example/public"
	airlockTestPartner   = "github.com/partner/widgets"
	airlockTestStranger  = "github.com/stranger/widgets"
	airlockTestRepoID    = 424242
	airlockTestPartnerID = 515151
	airlockTestPin       = "example-pin/test"
)

type airlockRig struct {
	token, placeholder, password    string
	tokenB, placeholderB, passwordB string
	ca                              string
	authority                       *ciphertest.ProxyAuthority
	broker, proxy, direct           *httptest.Server
	directPort                      string
	origin                          string
	pinned, parent                  string

	mu            sync.Mutex
	deny          bool
	refuseTunnels bool
	services      []string
	profiles      []string
	grantIDs      []string
	grantProfiles map[string]string
	connects      []string
	carried       []string
	refusals      []string
	gitHub        []string
	bearers       []string
	gitBasics     []string
	directDials   int
}

type airlockDialCount struct {
	net.Listener
	rig *airlockRig
}

func (l airlockDialCount) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.rig.mu.Lock()
		l.rig.directDials++
		l.rig.mu.Unlock()
	}
	return conn, err
}

func (r *airlockRig) dials() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.directDials
}

type airlockLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *airlockLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(p))
	return len(p), nil
}

func newAirlockRig(t *testing.T) *airlockRig {
	t.Helper()
	authority, err := ciphertest.NewProxyAuthority("codegraph airlock test authority")
	if err != nil {
		t.Fatal(err)
	}
	r := &airlockRig{
		token: "ghs_codegraph_scheduler_" + strings.Repeat("t", 24), placeholder: "agent-secrets-placeholder-" + strings.Repeat("p", 24),
		password:     "airlock-password-" + strings.Repeat("w", 24),
		tokenB:       "ghs_codegraph_partner_" + strings.Repeat("u", 24),
		placeholderB: "agent-secrets-placeholder-" + strings.Repeat("q", 24),
		passwordB:    "airlock-password-" + strings.Repeat("v", 24),
		authority:    authority, grantProfiles: map[string]string{},
		ca: writeFile(t, "airlock-ca.crt", string(authority.CertificatePEM())),
	}
	r.origin, r.parent, r.pinned = airlockOrigin(t)
	r.broker = httptest.NewServer(http.HandlerFunc(r.serveBroker))
	t.Cleanup(r.broker.Close)
	r.proxy = httptest.NewServer(http.HandlerFunc(r.serveProxy))
	t.Cleanup(r.proxy.Close)
	leaf, _, err := authority.Leaf([]string{airlockTestAPIHost})
	if err != nil {
		t.Fatal(err)
	}
	r.direct = httptest.NewUnstartedServer(http.HandlerFunc(r.serveGitHub))
	r.direct.Listener = airlockDialCount{Listener: r.direct.Listener, rig: r}
	r.direct.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12}
	r.direct.StartTLS()
	if _, r.directPort, err = net.SplitHostPort(r.direct.Listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.direct.Close)
	return r
}

func (r *airlockRig) settings(t *testing.T) map[string]string {
	t.Helper()
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"system:serviceaccount:example:codegraph-bases","kubernetes.io":{"pod":{"uid":"pod-uid"}}}`))
	settings := map[string]string{}
	for name, value := range bundleFixtureSettings() {
		settings[codegraphSetting+name] = value
	}
	settings["DISPATCH_ROLES"] = "codegraph-bases"
	settings[codegraphSetting+"PRIVATE_SOURCES"] = airlockTestListed + "," + airlockTestPartner
	settings[codegraphSetting+"SOURCE_BUNDLE_BUCKET"] = "example-dedicated-source"
	settings[codegraphSetting+"SOURCE_BUNDLE_FALLBACK"] = airlockTestListed + "," + airlockTestPartner
	settings[codegraphSetting+"GITHUB_READ_BROKER_PROFILES"] = airlockTestProfiles
	settings[codegraphSetting+"GITHUB_READ_BROKER_SERVICE"] = airlockTestService
	settings["DISPATCH_AGENT_SECRETS_URL"] = r.broker.URL
	settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "projected-token", "eyJhbGciOiJSUzI1NiJ9."+claims+".c2ln\n")
	settings["DISPATCH_BROKER_URL"] = r.broker.URL
	settings["DISPATCH_BROKER_PROXY_URL"] = r.proxy.URL
	settings["DISPATCH_BROKER_CA_FILE"] = r.ca
	settings["DISPATCH_GITHUB_API_BASE"] = "https://" + net.JoinHostPort(airlockTestAPIHost, r.directPort)
	return settings
}

// backend is the scheduler's backend as the role builds it from settings with the read profiles.
func (r *airlockRig) backend(t *testing.T, settings map[string]string) *codegraphBackend {
	t.Helper()
	boot := resolveWith(t, settings)
	reads, err := newCodegraphGitHub(boot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reads.app != nil {
		t.Fatal("the scheduler with read profiles built a GitHub App client")
	}
	t.Cleanup(func() {
		if dials := r.dials(); dials != 0 {
			t.Errorf("the scheduler dialed GitHub's API %d times around the airlock", dials)
		}
	})
	return &codegraphBackend{config: boot.Codegraph, github: reads.app, airlock: reads.airlock, githubURL: boot.GitHubAPIBase}
}

func (r *airlockRig) appBackend(t *testing.T, tokens func(context.Context, string, string) (string, int64, time.Time, error)) *codegraphBackend {
	t.Helper()
	settings := r.settings(t)
	for _, name := range []string{"GITHUB_READ_BROKER_PROFILES", "GITHUB_READ_BROKER_SERVICE"} {
		delete(settings, codegraphSetting+name)
	}
	boot := resolveWith(t, settings)
	app, err := r.directReader(boot.GitHubAPIBase, tokens)
	if err != nil {
		t.Fatal(err)
	}
	return &codegraphBackend{config: boot.Codegraph, github: app, githubURL: boot.GitHubAPIBase}
}

func (r *airlockRig) directReader(base string, tokens func(context.Context, string, string) (string, int64, time.Time, error)) (*githubapp.Client, error) {
	dialer := &net.Dialer{}
	direct := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: r.authority.Pool(), MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != net.JoinHostPort(airlockTestAPIHost, r.directPort) {
				return nil, fmt.Errorf("the direct reader dialed %s", address)
			}
			return dialer.DialContext(ctx, network, r.direct.Listener.Addr().String())
		},
	}}
	return githubapp.NewRepositoryReader(base, tokens, githubapp.WithHTTPClient(direct))
}

func (r *airlockRig) secrets(profile string) (token, placeholder, password string) {
	if profile == airlockTestProfileB {
		return r.tokenB, r.placeholderB, r.passwordB
	}
	return r.token, r.placeholder, r.password
}

func (r *airlockRig) serveBroker(w http.ResponseWriter, req *http.Request) {
	var body map[string]string
	_ = json.NewDecoder(req.Body).Decode(&body)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case req.Method != http.MethodPost:
		http.NotFound(w, req)
	case req.URL.Path == "/v1/launcher-credentials/token":
		object, err := ciphertest.VerifyRequestObject(body["request"], "http://"+req.Host, time.Minute, time.Now())
		if err != nil {
			http.Error(w, "unsigned login", http.StatusBadRequest)
			return
		}
		r.services = append(r.services, object.Service())
		fmt.Fprint(w, `{"credential_id":"launcher-1"}`)
	case req.URL.Path == "/v1/enrollments":
		_ = json.NewEncoder(w).Encode(map[string]any{"enrollment_id": "enrollment-1", "lease_expires_at": time.Now().Add(time.Hour)})
	case req.URL.Path == "/v1/requests":
		object, err := ciphertest.VerifyRequestObject(body["request"], "http://"+req.Host, time.Minute, time.Now())
		if err != nil || len(object.Details) != 1 {
			http.Error(w, "unsigned request", http.StatusBadRequest)
			return
		}
		r.profiles = append(r.profiles, object.Details[0].Identifier)
		if r.deny {
			fmt.Fprint(w, `{"state":"denied","request_id":"request-1","detail":"requester-not-listed"}`)
			return
		}
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", len(r.profiles))
		r.grantIDs = append(r.grantIDs, id)
		r.grantProfiles[id] = object.Details[0].Identifier
		fmt.Fprintf(w, `{"state":"granted","request_id":"request-1","grant_id":%q}`, id)
	case strings.HasPrefix(req.URL.Path, "/v1/grants/") && strings.HasSuffix(req.URL.Path, "/values") &&
		r.grantProfiles[strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1/grants/"), "/values")] != "":
		profile := r.grantProfiles[strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1/grants/"), "/values")]
		_, placeholder, password := r.secrets(profile)
		_ = json.NewEncoder(w).Encode(map[string]any{"values": map[string]string{}, "airlock": map[string]any{
			"proxy_password": password, "names": map[string]any{profile: map[string]string{"value": placeholder}},
		}})
	default:
		http.NotFound(w, req)
	}
}

// rules is the two profiles as the deployment declares them: a kind bound to GitHub's two hosts,
// and for each profile an allow list of the reads the scheduler makes of its one repository.
func airlockRules() proxyrules.Rules {
	rows := func(repo string) []proxyrules.Allow {
		return []proxyrules.Allow{
			{Method: http.MethodGet, PathPrefix: "/repos/" + repo, Host: airlockTestAPIHost},
			{Method: http.MethodGet, PathExact: "/" + repo + ".git/info/refs", QueryExact: proxyrules.NewExactQuery("service=git-upload-pack"), Host: airlockTestGitHost},
			{Method: http.MethodPost, PathExact: "/" + repo + ".git/git-upload-pack", Host: airlockTestGitHost},
		}
	}
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: "github", Hosts: []string{airlockTestAPIHost, airlockTestGitHost}, Ways: []string{proxyrules.WaySwap}}},
		Names: []proxyrules.Binding{
			{Name: airlockTestProfile, Kind: "github", Way: proxyrules.WaySwap, Allow: rows("example/sandbox")},
			{Name: airlockTestProfileB, Kind: "github", Way: proxyrules.WaySwap, Allow: rows("partner/widgets")},
		},
	}
}

func (r *airlockRig) serveProxy(w http.ResponseWriter, req *http.Request) {
	_, password, ok := strings.Cut(proxyCredentials(req.Header.Get("Proxy-Authorization")), ":")
	profile := map[string]string{r.password: airlockTestProfile, r.passwordB: airlockTestProfileB}[password]
	if req.Method != http.MethodConnect || !ok || profile == "" {
		w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
		http.Error(w, "a CONNECT with the grant's proxy password", http.StatusProxyAuthRequired)
		return
	}
	r.mu.Lock()
	refuse := r.refuseTunnels
	r.mu.Unlock()
	if refuse {
		http.Error(w, "this airlock refuses every tunnel", http.StatusForbidden)
		return
	}
	host, port, err := net.SplitHostPort(req.Host)
	if err != nil || !(host == airlockTestAPIHost && port == r.directPort || host == airlockTestGitHost && port == "443") {
		http.Error(w, "this proxy carries no request for "+req.Host, http.StatusForbidden)
		return
	}
	r.mu.Lock()
	r.connects = append(r.connects, host)
	r.mu.Unlock()
	leaf, _, err := r.authority.Leaf([]string{host})
	if err != nil {
		http.Error(w, "no certificate", http.StatusInternalServerError)
		return
	}
	conn, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buffered.Flush() != nil {
		return
	}
	tunnel := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12})
	closed := make(chan struct{})
	var once sync.Once
	server := &http.Server{
		ErrorLog: log.New(io.Discard, "", 0),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				once.Do(func() { close(closed) })
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, inner *http.Request) {
			r.carry(w, inner, host, tunnel.ConnectionState().ServerName, profile)
		}),
	}
	_ = server.Serve(&airlockTunnel{conn: tunnel, closed: closed})
}

// carry decides one request in a tunnel as the airlock does (proxyrules) for the profile whose
// grant opened the tunnel, swaps that grant's placeholder for the profile's token, and hands it to
// the host's upstream.
func (r *airlockRig) carry(w http.ResponseWriter, inner *http.Request, host, sni, profile string) {
	hostHeader := inner.Host
	if host == airlockTestAPIHost {
		hostHeader = strings.TrimSuffix(hostHeader, ":"+r.directPort)
	}
	request := &proxyrules.Request{
		ConnectHost: host, ConnectPort: 443, SNI: sni, HostHeader: hostHeader, Method: inner.Method,
		Path: inner.URL.Path, RawPath: inner.URL.EscapedPath(), Query: inner.URL.RawQuery,
	}
	for name, values := range inner.Header {
		for _, value := range values {
			request.Headers = append(request.Headers, [2]string{name, value})
		}
	}
	token, placeholder, _ := r.secrets(profile)
	grant := proxyrules.Grant{Secret: profile, Placeholder: placeholder}
	swapped := proxyrules.Rewrite(airlockRules(), grant, token, request)
	r.mu.Lock()
	if swapped == nil {
		_, why := proxyrules.Decide(airlockRules(), grant, token, request)
		r.refusals = append(r.refusals, inner.Method+" "+request.RawPath+": "+why)
		r.mu.Unlock()
		http.Error(w, "the airlock refused the request: "+why, http.StatusForbidden)
		return
	}
	r.carried = append(r.carried, host+" "+inner.Method+" "+request.RawPath)
	r.mu.Unlock()
	inner.Header = http.Header{}
	for _, header := range swapped.Headers {
		inner.Header.Add(header[0], header[1])
	}
	if host == airlockTestGitHost {
		r.serveGit(w, inner)
		return
	}
	r.serveGitHub(w, inner)
}

type airlockTunnel struct {
	conn   net.Conn
	closed <-chan struct{}
	served bool
}

func (l *airlockTunnel) Accept() (net.Conn, error) {
	if !l.served {
		l.served = true
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *airlockTunnel) Close() error { return nil }

func (l *airlockTunnel) Addr() net.Addr { return l.conn.LocalAddr() }

func proxyCredentials(value string) string {
	scheme, payload, ok := strings.Cut(value, " ")
	if !ok || !strings.EqualFold(scheme, "basic") {
		return ""
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return ""
	}
	return string(decoded)
}

func (r *airlockRig) authorization(value string) string {
	switch value {
	case "":
		return "none"
	case "Bearer " + r.token:
		return "token"
	case "Bearer " + r.tokenB:
		return "token-b"
	case "Bearer " + r.placeholder, "Bearer " + r.placeholderB:
		return "placeholder"
	}
	return "other"
}

// serveGitHub is GitHub's API: every repository but the public one is private, and answers 404 to
// a read without its owner's token, as GitHub does: profile A's token for the owner example, and
// profile B's for the owner partner. The public one answers anyone.
func (r *airlockRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	seen := r.authorization(req.Header.Get("Authorization"))
	r.mu.Lock()
	r.gitHub = append(r.gitHub, req.Method+" "+req.URL.EscapedPath())
	r.bearers = append(r.bearers, seen)
	r.mu.Unlock()
	var repo, rest string
	for _, candidate := range []string{"example/sandbox", "example/hidden", "example/public", "partner/widgets", "stranger/widgets"} {
		if req.URL.Path == "/repos/"+candidate {
			repo = candidate
		} else if after, found := strings.CutPrefix(req.URL.Path, "/repos/"+candidate+"/"); found {
			repo, rest = candidate, after
		}
	}
	want := map[bool]string{true: "token-b", false: "token"}[strings.HasPrefix(repo, "partner/")]
	if repo == "" || (repo != "example/public" && seen != want) || req.Method != http.MethodGet {
		http.NotFound(w, req)
		return
	}
	id := map[string]int{"example/sandbox": airlockTestRepoID, "partner/widgets": airlockTestPartnerID}[repo]
	if id == 0 {
		id = airlockTestRepoID + 1
	}
	switch {
	case rest == "":
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"private":%t,"default_branch":"main"}`, id, repo, repo != "example/public")
	case strings.HasPrefix(rest, "git/ref/heads/"):
		fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"sha":%q,"type":"commit"}}`, strings.TrimPrefix(rest, "git/ref/heads/"), r.pinned)
	case rest == "activity":
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"ref": "refs/heads/main", "activity_type": "push", "before": r.parent, "after": r.pinned, "timestamp": airlockLagAt.Add(-15 * time.Minute),
		}})
	case rest == "compare/"+r.pinned+"..."+r.parent:
		fmt.Fprint(w, `{"status":"behind"}`)
	default:
		http.NotFound(w, req)
	}
}

var airlockLagAt = time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

func (r *airlockRig) serveGit(w http.ResponseWriter, req *http.Request) {
	user, password, ok := req.BasicAuth()
	want := map[bool]string{true: r.tokenB, false: r.token}[strings.HasPrefix(req.URL.Path, "/partner/")]
	r.mu.Lock()
	switch {
	case ok && user == "x-access-token" && password == r.token:
		r.gitBasics = append(r.gitBasics, "token")
	case ok && user == "x-access-token" && password == r.tokenB:
		r.gitBasics = append(r.gitBasics, "token-b")
	default:
		r.gitBasics = append(r.gitBasics, "other")
	}
	r.mu.Unlock()
	if !ok || password != want {
		w.Header().Set("WWW-Authenticate", `Basic realm="github"`)
		http.Error(w, "Bad credentials", http.StatusUnauthorized)
		return
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		http.Error(w, "no git", http.StatusInternalServerError)
		return
	}
	backend := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + r.origin, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1"}}
	backend.ServeHTTP(w, req)
}

// airlockOrigin is the root of the origins of the two repositories the profiles read,
// example/sandbox.git and partner/widgets.git, each with a parent commit and the pinned commit on
// main.
func airlockOrigin(t *testing.T) (root, parent, pinned string) {
	t.Helper()
	root = t.TempDir()
	work := t.TempDir()
	bundleTestGit(t, work, "init", "-q", "-b", "main")
	for _, content := range []string{"parent", "pinned"} {
		if err := os.WriteFile(filepath.Join(work, "tracked"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		bundleTestGit(t, work, "add", "tracked")
		bundleTestGit(t, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", content)
	}
	for _, repo := range []string{"example/sandbox.git", "partner/widgets.git"} {
		bare := filepath.Join(root, repo)
		if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
			t.Fatal(err)
		}
		bundleTestGit(t, work, "init", "-q", "--bare", "-b", "main", bare)
		bundleTestGit(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
		bundleTestGit(t, work, "push", "-q", bare, "main")
	}
	return root, bundleTestGit(t, work, "rev-parse", "HEAD~1"), bundleTestGit(t, work, "rev-parse", "HEAD")
}

func (r *airlockRig) snapshot() (connects, carried, refusals, gitHub, bearers, profiles, services []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.connects), slices.Clone(r.carried), slices.Clone(r.refusals), slices.Clone(r.gitHub),
		slices.Clone(r.bearers), slices.Clone(r.profiles), slices.Clone(r.services)
}

func airlockSource(repo string, id int64) codegraphsched.Source {
	return codegraphsched.Source{Repo: repo, RepositoryID: id, DefaultBranch: "main", Enabled: true}
}

func TestCodegraphSchedulerReadsAListedPrivateSourceOnlyThroughTheAirlock(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	source := airlockSource(airlockTestListed, airlockTestRepoID)
	source.DefaultBranch = airlockTestPin
	head, err := backend.Head(t.Context(), source)
	if err != nil || head != rig.pinned {
		t.Fatalf("Head of the listed source = %q, %v; want the pinned commit %s", head, err, rig.pinned)
	}
	connects, carried, refusals, gitHub, bearers, profiles, services := rig.snapshot()
	if !slices.Equal(services, []string{airlockTestService}) || !slices.Equal(profiles, []string{airlockTestProfile}) {
		t.Fatalf("the broker saw logins as %q and requests for %q, want the configured service and profile", services, profiles)
	}
	if len(refusals) != 0 || len(carried) != 2 || len(connects) == 0 {
		t.Fatalf("the airlock carried %q and refused %q over CONNECTs to %q, want the repository and branch reads", carried, refusals, connects)
	}
	for _, host := range connects {
		if host != airlockTestAPIHost {
			t.Fatalf("the scheduler opened a tunnel to %s", host)
		}
	}
	if len(gitHub) != len(carried) {
		t.Fatalf("GitHub saw %q, the airlock carried %q: a read went around the airlock", gitHub, carried)
	}
	for _, seen := range bearers {
		if seen != "token" {
			t.Fatalf("GitHub saw authorizations %q, want only the token the airlock swapped in", bearers)
		}
	}
}

func TestCodegraphSchedulerLogsEachGrantUseWithoutItsSecrets(t *testing.T) {
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	logs := &airlockLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)
	if _, err := backend.Head(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID)); err != nil {
		t.Fatal(err)
	}
	logs.mu.Lock()
	defer logs.mu.Unlock()
	rig.mu.Lock()
	defer rig.mu.Unlock()
	var used int
	for _, line := range logs.lines {
		for _, secret := range []string{rig.placeholder, rig.password, rig.token} {
			if strings.Contains(line, secret) {
				t.Fatalf("a log line carries a credential: %d bytes", len(line))
			}
		}
		if strings.Contains(line, "airlock GitHub grant used") {
			used++
			for _, want := range []string{airlockTestProfile, airlockTestListed, rig.grantIDs[len(rig.grantIDs)-1]} {
				if !strings.Contains(line, want) {
					t.Fatalf("the grant use line %q does not name %s", line, want)
				}
			}
		}
	}
	if used != 1 {
		t.Fatalf("logged %d grant uses, want one", used)
	}
}

func TestCodegraphSchedulerMakesNoGitHubCallWhenTheGrantIsRefused(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	rig.mu.Lock()
	rig.deny = true
	rig.mu.Unlock()
	backend := rig.backend(t, rig.settings(t))
	head, err := backend.Head(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID))
	if err == nil || head != "" || !strings.Contains(err.Error(), "denied") || !strings.Contains(err.Error(), airlockTestListed) {
		t.Fatalf("Head with a denied grant = %q, %v; want an error naming the denial and the repository", head, err)
	}
	if _, err := backend.readLag(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID), rig.parent, airlockLagAt); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("readLag with a denied grant: %v, want the denial", err)
	}
	connects, _, _, gitHub, _, profiles, _ := rig.snapshot()
	if len(connects) != 0 || len(gitHub) != 0 || len(profiles) != 2 {
		t.Fatalf("after two denied grants: tunnels %q, GitHub calls %q, broker requests %q; want no call past the broker", connects, gitHub, profiles)
	}
}

func TestCodegraphSchedulerMakesNoGitHubCallWithAnEmptyPlaceholder(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	rig.mu.Lock()
	rig.placeholder = ""
	rig.mu.Unlock()
	backend := rig.backend(t, rig.settings(t))
	source := airlockSource(airlockTestListed, airlockTestRepoID)
	if head, err := backend.Head(t.Context(), source); err == nil || head != "" {
		t.Fatalf("Head with an empty placeholder = %q, %v; want an error", head, err)
	}
	if _, err := backend.readLag(t.Context(), source, rig.parent, airlockLagAt); err == nil {
		t.Fatal("readLag with an empty placeholder succeeded")
	}
	request := codegraphsched.JobRequest{
		Kind: codegraphsched.KindFull, Name: "cgb-full-sandbox", RunID: bundleFixtureRun, ChainID: "sandbox-chain", Attempt: 1,
		Source: source, Target: rig.pinned, Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
	}
	request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
	if stage, err := backend.PrepareBundle(t.Context(), request, nil); err == nil || stage != nil {
		t.Fatalf("PrepareBundle with an empty placeholder: %v; want an error and nothing to stage", err)
	}
	connects, carried, refusals, gitHub, _, profiles, _ := rig.snapshot()
	if len(profiles) == 0 || len(connects) != 0 || len(carried) != 0 || len(refusals) != 0 || len(gitHub) != 0 {
		t.Fatalf("after grants with an empty placeholder: broker requests %q, tunnels %q, carried %q, refused %q, GitHub calls %q; want the requests and no call past the broker",
			profiles, connects, carried, refusals, gitHub)
	}
}

// TestCodegraphSchedulerReadsEachOwnerThroughItsOwnProfile reads a repository of the owner that
// profile B covers, as the scheduler reads Legion: its repository and branch reads, its branch lag
// and its source bundle all go through the airlock under profile B, and GitHub sees only profile
// B's token. A repository of profile A's owner, read by the same backend, goes under profile A.
func TestCodegraphSchedulerReadsEachOwnerThroughItsOwnProfile(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	partner := airlockSource(airlockTestPartner, airlockTestPartnerID)
	if head, err := backend.Head(t.Context(), partner); err != nil || head != rig.pinned {
		t.Fatalf("Head of the partner source = %q, %v; want the pinned commit %s through profile B", head, err, rig.pinned)
	}
	if behind, err := backend.readLag(t.Context(), partner, rig.parent, airlockLagAt); err != nil || behind != 15*time.Minute {
		t.Fatalf("readLag of the partner source = %v, %v; want the 15 minutes through profile B", behind, err)
	}
	request := codegraphsched.JobRequest{
		Kind: codegraphsched.KindFull, Name: "cgb-full-partner", RunID: bundleFixtureRun, ChainID: "partner-chain", Attempt: 1,
		Source: partner, Target: rig.pinned, Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
	}
	request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
	if _, err := backend.PrepareBundle(t.Context(), request, nil); err != nil {
		t.Fatalf("PrepareBundle of the partner source: %v", err)
	}
	grant, err := backend.airlockGrant(t.Context(), airlockTestPartner)
	if err != nil || grant == nil || grant.Profile != airlockTestProfileB {
		t.Fatalf("grant for the partner bundle fetch: %+v, %v; want profile B's", grant, err)
	}
	bundle, err := writeCodegraphBundle(t.Context(), t.TempDir(), airlockTestPartner, rig.pinned, "", grant)
	if err != nil {
		t.Fatalf("partner bundle fetch through the airlock: %v", err)
	}
	if got := bundleTestGit(t, rig.origin, "bundle", "list-heads", bundle); got != rig.pinned+" "+codegraphBundleRef {
		t.Fatalf("partner bundle advertises %q, want only the pinned commit", got)
	}
	_, carried, refusals, gitHub, bearers, profiles, _ := rig.snapshot()
	if len(profiles) == 0 || slices.ContainsFunc(profiles, func(profile string) bool { return profile != airlockTestProfileB }) {
		t.Fatalf("the broker saw requests for %q, want profile B's alone", profiles)
	}
	var refs, pack bool
	for _, read := range carried {
		refs = refs || read == airlockTestGitHost+" GET /partner/widgets.git/info/refs"
		pack = pack || read == airlockTestGitHost+" POST /partner/widgets.git/git-upload-pack"
	}
	if len(refusals) != 0 || !refs || !pack || len(gitHub) == 0 {
		t.Fatalf("the airlock carried %q and refused %q, GitHub saw %q; want every partner read through profile B", carried, refusals, gitHub)
	}
	rig.mu.Lock()
	basics := slices.Clone(rig.gitBasics)
	rig.mu.Unlock()
	if slices.ContainsFunc(bearers, func(seen string) bool { return seen != "token-b" }) || slices.ContainsFunc(basics, func(seen string) bool { return seen != "token-b" }) {
		t.Fatalf("GitHub saw authorizations %q and the git origin %q, want only profile B's token", bearers, basics)
	}
	if head, err := backend.Head(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID)); err != nil || head != rig.pinned {
		t.Fatalf("Head of profile A's source after profile B's reads = %q, %v", head, err)
	}
	if _, _, _, _, _, profiles, _ := rig.snapshot(); profiles[len(profiles)-1] != airlockTestProfile {
		t.Fatalf("the broker saw requests for %q, want profile A's last", profiles)
	}
}

// TestCodegraphSchedulerRefusesAnOwnerNoProfileCovers reads a repository whose owner no read profile
// covers: each read is source-unreadable before any call, with no broker request, no tunnel and no
// GitHub call. The backend lists the repository for a bundle, which startup refuses, so the read
// path alone decides.
func TestCodegraphSchedulerRefusesAnOwnerNoProfileCovers(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	backend.config.privateSources = append(slices.Clone(backend.config.privateSources), airlockTestStranger)
	backend.config.sourceBundleFallback = append(slices.Clone(backend.config.sourceBundleFallback), airlockTestStranger)
	stranger := airlockSource(airlockTestStranger, airlockTestPartnerID+1)
	if head, err := backend.Head(t.Context(), stranger); !errors.Is(err, codegraphsched.ErrSourceUnreadable) || head != "" {
		t.Fatalf("Head of an uncovered owner's repository = %q, %v; want source-unreadable", head, err)
	}
	if _, err := backend.readLag(t.Context(), stranger, rig.parent, airlockLagAt); !errors.Is(err, codegraphsched.ErrSourceUnreadable) {
		t.Fatalf("readLag of an uncovered owner's repository: %v; want source-unreadable", err)
	}
	request := codegraphsched.JobRequest{
		Kind: codegraphsched.KindFull, Name: "cgb-full-stranger", RunID: bundleFixtureRun, ChainID: "stranger-chain", Attempt: 1,
		Source: stranger, Target: rig.pinned, Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
	}
	request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
	if _, err := backend.PrepareBundle(t.Context(), request, nil); !errors.Is(err, codegraphsched.ErrSourceUnreadable) {
		t.Fatalf("PrepareBundle of an uncovered owner's repository: %v; want source-unreadable", err)
	}
	connects, _, _, gitHub, _, profiles, services := rig.snapshot()
	if len(connects) != 0 || len(gitHub) != 0 || len(profiles) != 0 || len(services) != 0 {
		t.Fatalf("uncovered reads opened tunnels %q, called GitHub %q and asked the broker for %q as %q; want no call", connects, gitHub, profiles, services)
	}
}

// TestCodegraphSchedulerReadsNoRepositoryWithoutAnInstallation reads in App mode a repository on
// which the App has no live installation: the read is source-unreadable and makes no GitHub call,
// where the scheduler once read it with no credential. An installed repository reads with its
// token.
func TestCodegraphSchedulerReadsNoRepositoryWithoutAnInstallation(t *testing.T) {
	t.Parallel()
	for _, missing := range []error{githubapp.ErrNoInstallation, githubapp.ErrInstallationSuspended} {
		t.Run(missing.Error(), func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			backend := rig.appBackend(t, func(context.Context, string, string) (string, int64, time.Time, error) {
				return "", 0, time.Time{}, missing
			})
			public := airlockSource(airlockTestPublic, airlockTestRepoID+1)
			if head, err := backend.Head(t.Context(), public); !errors.Is(err, codegraphsched.ErrSourceUnreadable) || head != "" {
				t.Fatalf("Head of a repository the App cannot read = %q, %v; want source-unreadable", head, err)
			}
			if _, err := backend.readLag(t.Context(), public, rig.parent, airlockLagAt); !errors.Is(err, codegraphsched.ErrSourceUnreadable) {
				t.Fatalf("readLag of a repository the App cannot read: %v; want source-unreadable", err)
			}
			if _, _, _, gitHub, _, _, _ := rig.snapshot(); len(gitHub) != 0 || rig.dials() != 0 {
				t.Fatalf("GitHub saw %q over %d connections with no installation token, want no call", gitHub, rig.dials())
			}
		})
	}
	t.Run("installed", func(t *testing.T) {
		t.Parallel()
		rig := newAirlockRig(t)
		backend := rig.appBackend(t, func(context.Context, string, string) (string, int64, time.Time, error) {
			return rig.token, 7, time.Now().Add(time.Hour), nil
		})
		if head, err := backend.Head(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID)); err != nil || head != rig.pinned {
			t.Fatalf("Head with the installation token = %q, %v; want the pinned commit", head, err)
		}
		if _, _, _, gitHub, bearers, _, _ := rig.snapshot(); len(gitHub) == 0 || slices.ContainsFunc(bearers, func(seen string) bool { return seen != "token" }) {
			t.Fatalf("GitHub saw %q with authorizations %q, want the installation token on each", gitHub, bearers)
		}
	})
}

// TestCodegraphSchedulerStagesNoBundleWithoutAnInstallation prepares in App mode the bundle of a
// repository on which the App has no installation, a suspended one, or no key at all: the bundle is
// source-unreadable, and GitHub sees no request but the installation lookup.
func TestCodegraphSchedulerStagesNoBundleWithoutAnInstallation(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	for _, row := range []struct {
		name, installation string
		key                bool
	}{
		{name: "no installation", key: true},
		{name: "a suspended installation", installation: `{"id":7,"suspended_at":"2026-01-01T00:00:00Z"}`, key: true},
		{name: "no App key"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			var mu sync.Mutex
			var asked []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.Method+" "+r.URL.Path)
				mu.Unlock()
				if r.Method != http.MethodGet || r.URL.Path != "/repos/example/sandbox/installation" || row.installation == "" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, row.installation)
			}))
			t.Cleanup(api.Close)
			backend := rig.appBackend(t, func(context.Context, string, string) (string, int64, time.Time, error) {
				return "", 0, time.Time{}, githubapp.ErrNoInstallation
			})
			backend.github = nil
			var want []string
			if row.key {
				app, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.example", PEM: pem}, api.URL)
				if err != nil {
					t.Fatal(err)
				}
				backend.github, want = app, []string{"GET /repos/example/sandbox/installation"}
			}
			request := codegraphsched.JobRequest{
				Kind: codegraphsched.KindFull, Name: "cgb-full-sandbox", RunID: bundleFixtureRun, ChainID: "sandbox-chain", Attempt: 1,
				Source: airlockSource(airlockTestListed, airlockTestRepoID), Target: rig.pinned, Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
			}
			request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
			if stage, err := backend.PrepareBundle(t.Context(), request, nil); !errors.Is(err, codegraphsched.ErrSourceUnreadable) || stage != nil {
				t.Fatalf("PrepareBundle in App mode: %v; want source-unreadable and nothing to stage", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, want) {
				t.Fatalf("GitHub's App API saw %q, want %q", asked, want)
			}
			if connects, _, _, gitHub, _, profiles, _ := rig.snapshot(); len(connects) != 0 || len(gitHub) != 0 || len(profiles) != 0 {
				t.Fatalf("PrepareBundle opened tunnels %q, read GitHub %q and asked the broker for %q; want none", connects, gitHub, profiles)
			}
		})
	}
}

func TestCodegraphSchedulerReadsNoRepositoryWithAnEmptyInstallationToken(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	rig := newAirlockRig(t)
	var mu sync.Mutex
	var asked, unsigned []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !ok || strings.TrimSpace(bearer) == "" {
			unsigned = append(unsigned, r.Method+" "+r.URL.Path)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		rest, _ := strings.CutPrefix(r.URL.Path, "/repos/example/sandbox")
		switch {
		case r.URL.Path == "/repos/example/sandbox/installation":
			_, _ = io.WriteString(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
		case r.URL.Path == "/app/installations/7":
			_, _ = io.WriteString(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
		case r.URL.Path == "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case rest == "":
			fmt.Fprintf(w, `{"id":%d,"full_name":"example/sandbox","private":true,"default_branch":"main"}`, airlockTestRepoID)
		case rest == "/git/ref/heads/main":
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, rig.pinned)
		case rest == "/activity":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"ref": "refs/heads/main", "activity_type": "push", "before": rig.parent, "after": rig.pinned, "timestamp": airlockLagAt.Add(-15 * time.Minute),
			}})
		default:
			_, _ = io.WriteString(w, `{"status":"behind"}`)
		}
	}))
	t.Cleanup(api.Close)
	settings := rig.settings(t)
	for _, name := range []string{"GITHUB_READ_BROKER_PROFILES", "GITHUB_READ_BROKER_SERVICE"} {
		delete(settings, codegraphSetting+name)
	}
	settings["DISPATCH_GITHUB_API_BASE"] = api.URL
	boot := resolveWith(t, settings)
	reads, err := newCodegraphGitHub(boot, &auth.AppConfig{ClientID: "Iv1.example", PEM: pem})
	if err != nil {
		t.Fatal(err)
	}
	backend := &codegraphBackend{config: boot.Codegraph, github: reads.app, githubURL: boot.GitHubAPIBase}
	source := airlockSource(airlockTestListed, airlockTestRepoID)
	if head, err := backend.Head(t.Context(), source); !errors.Is(err, codegraphsched.ErrSourceUnreadable) || head != "" {
		t.Fatalf("Head with an empty installation token = %q, %v; want source-unreadable", head, err)
	}
	if _, err := backend.readLag(t.Context(), source, rig.parent, airlockLagAt); !errors.Is(err, codegraphsched.ErrSourceUnreadable) {
		t.Fatalf("readLag with an empty installation token: %v; want source-unreadable", err)
	}
	request := codegraphsched.JobRequest{
		Kind: codegraphsched.KindFull, Name: "cgb-full-sandbox", RunID: bundleFixtureRun, ChainID: "sandbox-chain", Attempt: 1,
		Source: source, Target: rig.pinned, Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
	}
	request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
	if stage, err := backend.PrepareBundle(t.Context(), request, nil); !errors.Is(err, codegraphsched.ErrSourceUnreadable) || stage != nil {
		t.Fatalf("PrepareBundle with an empty installation token: %v; want source-unreadable and nothing to stage", err)
	}
	mu.Lock()
	defer mu.Unlock()
	app := []string{"GET /repos/example/sandbox/installation", "GET /app/installations/7", "POST /app/installations/7/access_tokens"}
	if len(asked) == 0 || len(unsigned) != 0 || slices.ContainsFunc(asked, func(call string) bool { return !slices.Contains(app, call) }) {
		t.Fatalf("GitHub saw %q, %q of them with no credential; want the App's installation and mint calls alone", asked, unsigned)
	}
}

// TestCodegraphSchedulerReadsEveryRepositoryOfACoveredOwnerOnlyThroughTheAirlock reads a
// repository the private sources do not list, of an owner profile A covers: the read goes through
// the airlock under profile A, which refuses it, and it is not retried another way.
func TestCodegraphSchedulerReadsEveryRepositoryOfACoveredOwnerOnlyThroughTheAirlock(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	if head, err := backend.Head(t.Context(), airlockSource(airlockTestHidden, airlockTestRepoID+1)); err == nil || head != "" {
		t.Fatalf("Head of a repository the airlock refuses = %q, %v; want an error", head, err)
	}
	_, _, refusals, gitHub, _, profiles, _ := rig.snapshot()
	if len(refusals) == 0 || !strings.Contains(refusals[0], "not allowed by the profile's rule") {
		t.Fatalf("the airlock refused %q, want the read outside the profile's allow list", refusals)
	}
	if len(gitHub) != 0 || !slices.Equal(profiles, []string{airlockTestProfile}) {
		t.Fatalf("GitHub saw %q after the refusal and the broker %q: the read was retried another way", gitHub, profiles)
	}
}

// TestCodegraphSchedulerReadsTestSourcesThroughTheAirlockInTestOnlyMode reads a test source as the
// staging scheduler does: test-only mode with the read profiles reads through the airlock.
func TestCodegraphSchedulerReadsTestSourcesThroughTheAirlockInTestOnlyMode(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	settings := rig.settings(t)
	settings[codegraphSetting+"TEST_ONLY"] = "1"
	delete(settings, codegraphSetting+"SOURCE_BUNDLE_BUCKET")
	delete(settings, codegraphSetting+"SOURCE_BUNDLE_FALLBACK")
	backend := rig.backend(t, settings)
	if !backend.config.testOnly {
		t.Fatal("the settings did not configure test-only mode")
	}
	source := airlockSource(airlockTestListed, airlockTestRepoID)
	source.Test = true
	if head, err := backend.Head(t.Context(), source); err != nil || head != rig.pinned {
		t.Fatalf("Head of a test source in test-only mode = %q, %v; want the pinned commit", head, err)
	}
	_, carried, _, gitHub, bearers, profiles, _ := rig.snapshot()
	if !slices.Equal(profiles, []string{airlockTestProfile}) || len(carried) == 0 || len(gitHub) != len(carried) ||
		slices.ContainsFunc(bearers, func(seen string) bool { return seen != "token" }) {
		t.Fatalf("test-only read: broker %q, airlock %q, GitHub %q with %q; want profile A through the airlock", profiles, carried, gitHub, bearers)
	}
}

// TestCodegraphSchedulerRefusesToStartWithNoGitHubCredential starts a scheduler with neither the
// App key nor read profiles: it would read GitHub with no credential, so it refuses, naming both.
func TestCodegraphSchedulerRefusesToStartWithNoGitHubCredential(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	settings := rig.settings(t)
	for _, name := range []string{"GITHUB_READ_BROKER_PROFILES", "GITHUB_READ_BROKER_SERVICE"} {
		delete(settings, codegraphSetting+name)
	}
	boot := resolveWith(t, settings)
	if _, err := newCodegraphGitHub(boot, nil); err == nil || !strings.Contains(err.Error(), "DISPATCH_APP_PEM_B64") ||
		!strings.Contains(err.Error(), codegraphSetting+"GITHUB_READ_BROKER_PROFILES") {
		t.Fatalf("a scheduler with no GitHub credential: %v, want a refusal naming the App key and the read profiles", err)
	}
}

// TestCodegraphSourceBundleFetchErrorCarriesNoProxyCredential fetches through an airlock that
// refuses every tunnel: the fetch fails, and its error holds neither the proxy password nor the
// placeholder nor the token.
func TestCodegraphSourceBundleFetchErrorCarriesNoProxyCredential(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	grant, err := backend.airlockGrant(t.Context(), airlockTestListed)
	if err != nil || grant == nil {
		t.Fatalf("grant for the bundle fetch: %v", err)
	}
	rig.mu.Lock()
	rig.refuseTunnels = true
	rig.mu.Unlock()
	_, err = writeCodegraphBundle(t.Context(), t.TempDir(), airlockTestListed, rig.pinned, "", grant)
	if err == nil {
		t.Fatal("the fetch through a refusing airlock succeeded")
	}
	for _, secret := range []string{rig.password, rig.placeholder, rig.token, grant.ProxyURL()} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the fetch error carries a credential (%d bytes of error)", len(err.Error()))
		}
	}
}

func TestCodegraphSchedulerReadsBranchLagThroughTheAirlock(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	behind, err := backend.readLag(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID), rig.parent, airlockLagAt)
	if err != nil || behind != 15*time.Minute {
		t.Fatalf("readLag = %v, %v; want the 15 minutes since the push the base does not cover", behind, err)
	}
	_, carried, refusals, gitHub, bearers, _, _ := rig.snapshot()
	var activity, compare bool
	for _, read := range carried {
		activity = activity || strings.HasPrefix(read, airlockTestAPIHost+" GET /repos/example/sandbox/activity")
		compare = compare || strings.HasPrefix(read, airlockTestAPIHost+" GET /repos/example/sandbox/compare/")
	}
	if !activity || !compare || len(refusals) != 0 || len(gitHub) != len(carried) {
		t.Fatalf("the airlock carried %q and refused %q; GitHub saw %q; want the activity and compare reads through it", carried, refusals, gitHub)
	}
	for _, seen := range bearers {
		if seen != "token" {
			t.Fatalf("GitHub saw authorizations %q, want only the swapped token", bearers)
		}
	}
}

func TestCodegraphSchedulerFetchesTheSourceBundleThroughTheAirlock(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	request := codegraphsched.JobRequest{
		Kind: codegraphsched.KindFull, Name: "cgb-full-fixture", RunID: bundleFixtureRun, ChainID: "fixture-chain", Attempt: 1,
		Source: airlockSource(airlockTestListed, airlockTestRepoID), Target: rig.pinned,
		Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64)},
	}
	request.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(request)}
	if _, err := backend.PrepareBundle(t.Context(), request, nil); err != nil {
		t.Fatalf("PrepareBundle of the listed source: %v", err)
	}
	wrong := request
	wrong.Source.RepositoryID++
	wrong.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(wrong)}
	if _, err := backend.PrepareBundle(t.Context(), wrong, nil); err == nil || !strings.Contains(err.Error(), "GitHub names repository ID") {
		t.Fatalf("PrepareBundle for another repository ID: %v, want the ID mismatch", err)
	}
	grant, err := backend.airlockGrant(t.Context(), airlockTestListed)
	if err != nil || grant == nil {
		t.Fatalf("grant for the bundle fetch: %v", err)
	}
	work := t.TempDir()
	bundle, err := writeCodegraphBundle(t.Context(), work, airlockTestListed, rig.pinned, "", grant)
	if err != nil {
		t.Fatalf("bundle fetch through the airlock: %v", err)
	}
	if got := bundleTestGit(t, rig.origin, "bundle", "list-heads", bundle); got != rig.pinned+" "+codegraphBundleRef {
		t.Fatalf("bundle advertises %q, want only the pinned commit", got)
	}
	connects, carried, refusals, _, _, _, _ := rig.snapshot()
	var refs, pack bool
	for _, read := range carried {
		refs = refs || read == airlockTestGitHost+" GET /example/sandbox.git/info/refs"
		pack = pack || read == airlockTestGitHost+" POST /example/sandbox.git/git-upload-pack"
	}
	if !refs || !pack || len(refusals) != 0 || !slices.Contains(connects, airlockTestGitHost) {
		t.Fatalf("the airlock carried %q and refused %q over CONNECTs to %q; want the fetch's refs and pack reads", carried, refusals, connects)
	}
	rig.mu.Lock()
	basics := slices.Clone(rig.gitBasics)
	rig.mu.Unlock()
	if len(basics) == 0 || slices.ContainsFunc(basics, func(seen string) bool { return seen != "token" }) {
		t.Fatalf("the git origin saw %q, want only the token the airlock swapped in", basics)
	}
	config, err := os.ReadFile(filepath.Join(work, "repository", "config"))
	if err != nil || strings.Contains(string(config), rig.placeholder) || strings.Contains(string(config), rig.password) {
		t.Fatalf("the fetch's Git config could not be read or kept a credential: %v", err)
	}
}

func TestCodegraphSchedulerRefusesTheAppKeyWithTheReadProfile(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	boot := resolveWith(t, rig.settings(t))
	if _, err := newCodegraphGitHub(boot, &auth.AppConfig{PEM: "unused"}); err == nil || !strings.Contains(err.Error(), "App key") {
		t.Fatalf("an App key with the read profile: %v, want a refusal naming the App key", err)
	}
	_, _, _, _, _, profiles, services := rig.snapshot()
	if len(profiles) != 0 || len(services) != 0 {
		t.Fatal("the refused configuration called the broker")
	}
}
