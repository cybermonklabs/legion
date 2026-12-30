package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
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
)

const (
	airlockTestProfile = "EXAMPLE_SCHEDULER_GITHUB_READ"
	airlockTestService = "example-scheduler"
	airlockTestAPIHost = "api.github.test"
	airlockTestGitHost = "github.com"
	airlockTestListed  = "github.com/example/sandbox"
	airlockTestHidden  = "github.com/example/hidden"
	airlockTestPublic  = "github.com/example/public"
	airlockTestRepoID  = 424242
	airlockTestPin     = "example-pin/test"
)

type airlockRig struct {
	token, placeholder, password string
	ca                           string
	authority                    *ciphertest.ProxyAuthority
	broker, proxy, direct        *httptest.Server
	origin                       string
	pinned, parent               string

	mu        sync.Mutex
	deny      bool
	services  []string
	profiles  []string
	grantIDs  []string
	connects  []string
	carried   []string
	refusals  []string
	gitHub    []string
	bearers   []string
	gitBasics []string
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
		password: "airlock-password-" + strings.Repeat("w", 24), authority: authority,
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
	r.direct.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12}
	r.direct.StartTLS()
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
	settings[codegraphSetting+"PRIVATE_SOURCES"] = airlockTestListed
	settings[codegraphSetting+"SOURCE_BUNDLE_BUCKET"] = "example-dedicated-source"
	settings[codegraphSetting+"SOURCE_BUNDLE_FALLBACK"] = airlockTestListed
	settings[codegraphSetting+"GITHUB_READ_BROKER_PROFILE"] = airlockTestProfile
	settings[codegraphSetting+"GITHUB_READ_BROKER_SERVICE"] = airlockTestService
	settings["DISPATCH_AGENT_SECRETS_URL"] = r.broker.URL
	settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "projected-token", "eyJhbGciOiJSUzI1NiJ9."+claims+".c2ln\n")
	settings["DISPATCH_BROKER_URL"] = r.broker.URL
	settings["DISPATCH_BROKER_PROXY_URL"] = r.proxy.URL
	settings["DISPATCH_BROKER_CA_FILE"] = r.ca
	settings["DISPATCH_GITHUB_API_BASE"] = "https://" + airlockTestAPIHost
	return settings
}

// backend is the scheduler's backend as the role builds it from settings, with the direct reader
// dialing the fake GitHub for the API host the settings name.
func (r *airlockRig) backend(t *testing.T, settings map[string]string) *codegraphBackend {
	t.Helper()
	boot := resolveWith(t, settings)
	reads, err := newCodegraphGitHub(boot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reads.app != nil {
		t.Fatal("the scheduler with a read profile built a GitHub App client")
	}
	dialer := &net.Dialer{}
	direct := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: r.authority.Pool(), MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != airlockTestAPIHost+":443" {
				return nil, fmt.Errorf("the direct reader dialed %s", address)
			}
			return dialer.DialContext(ctx, network, r.direct.Listener.Addr().String())
		},
	}}
	public, err := githubapp.NewRepositoryReader(boot.GitHubAPIBase, func(context.Context, string, string) (string, int64, time.Time, error) {
		return "", 0, time.Time{}, githubapp.ErrNoInstallation
	}, githubapp.WithHTTPClient(direct))
	if err != nil {
		t.Fatal(err)
	}
	return &codegraphBackend{config: boot.Codegraph, github: public, airlock: reads.airlock, githubURL: boot.GitHubAPIBase}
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
		fmt.Fprintf(w, `{"state":"granted","request_id":"request-1","grant_id":%q}`, id)
	case len(r.grantIDs) > 0 && req.URL.Path == "/v1/grants/"+r.grantIDs[len(r.grantIDs)-1]+"/values":
		_ = json.NewEncoder(w).Encode(map[string]any{"values": map[string]string{}, "airlock": map[string]any{
			"proxy_password": r.password, "names": map[string]any{r.profiles[len(r.profiles)-1]: map[string]string{"value": r.placeholder}},
		}})
	default:
		http.NotFound(w, req)
	}
}

// rules is the profile as the deployment declares it: a kind bound to GitHub's two hosts, and an
// allow list of the reads the scheduler makes of the one listed repository.
func airlockRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: "github", Hosts: []string{airlockTestAPIHost, airlockTestGitHost}, Ways: []string{proxyrules.WaySwap}}},
		Names: []proxyrules.Binding{{Name: airlockTestProfile, Kind: "github", Way: proxyrules.WaySwap, Allow: []proxyrules.Allow{
			{Method: http.MethodGet, PathPrefix: "/repos/example/sandbox", Host: airlockTestAPIHost},
			{Method: http.MethodGet, PathExact: "/example/sandbox.git/info/refs", QueryExact: proxyrules.NewExactQuery("service=git-upload-pack"), Host: airlockTestGitHost},
			{Method: http.MethodPost, PathExact: "/example/sandbox.git/git-upload-pack", Host: airlockTestGitHost},
		}}},
	}
}

func (r *airlockRig) serveProxy(w http.ResponseWriter, req *http.Request) {
	_, password, ok := strings.Cut(proxyCredentials(req.Header.Get("Proxy-Authorization")), ":")
	if req.Method != http.MethodConnect || !ok || password != r.password {
		w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
		http.Error(w, "a CONNECT with the grant's proxy password", http.StatusProxyAuthRequired)
		return
	}
	host, port, err := net.SplitHostPort(req.Host)
	if err != nil || port != "443" || (host != airlockTestAPIHost && host != airlockTestGitHost) {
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
			r.carry(w, inner, host, tunnel.ConnectionState().ServerName)
		}),
	}
	_ = server.Serve(&airlockTunnel{conn: tunnel, closed: closed})
}

// carry decides one request in a tunnel as the airlock does (proxyrules), swaps the placeholder
// for the token, and hands it to the host's upstream.
func (r *airlockRig) carry(w http.ResponseWriter, inner *http.Request, host, sni string) {
	request := &proxyrules.Request{
		ConnectHost: host, ConnectPort: 443, SNI: sni, HostHeader: inner.Host, Method: inner.Method,
		Path: inner.URL.Path, RawPath: inner.URL.EscapedPath(), Query: inner.URL.RawQuery,
	}
	for name, values := range inner.Header {
		for _, value := range values {
			request.Headers = append(request.Headers, [2]string{name, value})
		}
	}
	grant := proxyrules.Grant{Secret: airlockTestProfile, Placeholder: r.placeholder}
	swapped := proxyrules.Rewrite(airlockRules(), grant, r.token, request)
	r.mu.Lock()
	if swapped == nil {
		_, why := proxyrules.Decide(airlockRules(), grant, r.token, request)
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
	case "Bearer " + r.placeholder:
		return "placeholder"
	}
	return "other"
}

// serveGitHub is GitHub's API: the listed and the hidden repositories are private, and answer 404
// to a read without the token, as GitHub does; the public one answers anyone.
func (r *airlockRig) serveGitHub(w http.ResponseWriter, req *http.Request) {
	seen := r.authorization(req.Header.Get("Authorization"))
	r.mu.Lock()
	r.gitHub = append(r.gitHub, req.Method+" "+req.URL.EscapedPath())
	r.bearers = append(r.bearers, seen)
	r.mu.Unlock()
	var repo, rest string
	for _, candidate := range []string{"example/sandbox", "example/hidden", "example/public"} {
		if req.URL.Path == "/repos/"+candidate {
			repo = candidate
		} else if after, found := strings.CutPrefix(req.URL.Path, "/repos/"+candidate+"/"); found {
			repo, rest = candidate, after
		}
	}
	if repo == "" || (repo != "example/public" && seen != "token") || req.Method != http.MethodGet {
		http.NotFound(w, req)
		return
	}
	id := airlockTestRepoID
	if repo != "example/sandbox" {
		id++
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
	r.mu.Lock()
	r.gitBasics = append(r.gitBasics, map[bool]string{true: "token", false: "other"}[ok && user == "x-access-token" && password == r.token])
	r.mu.Unlock()
	if !ok || password != r.token {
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

// airlockOrigin is the listed repository's origin, example/sandbox.git under its root, with a
// parent commit and the pinned commit on main.
func airlockOrigin(t *testing.T) (root, parent, pinned string) {
	t.Helper()
	root = t.TempDir()
	bare := filepath.Join(root, "example", "sandbox.git")
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	bundleTestGit(t, work, "init", "-q", "--bare", "-b", "main", bare)
	bundleTestGit(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	bundleTestGit(t, work, "init", "-q", "-b", "main")
	for _, content := range []string{"parent", "pinned"} {
		if err := os.WriteFile(filepath.Join(work, "tracked"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		bundleTestGit(t, work, "add", "tracked")
		bundleTestGit(t, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", content)
	}
	bundleTestGit(t, work, "push", "-q", bare, "main")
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

func TestCodegraphSchedulerReadsAnUnlistedRepositoryDirectlyWithNoCredential(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	backend := rig.backend(t, rig.settings(t))
	head, err := backend.Head(t.Context(), airlockSource(airlockTestPublic, airlockTestRepoID+1))
	if err != nil || head != rig.pinned {
		t.Fatalf("Head of the unlisted public repository = %q, %v; want the pinned commit", head, err)
	}
	if _, err := backend.Head(t.Context(), airlockSource(airlockTestHidden, airlockTestRepoID+1)); err == nil {
		t.Fatal("an unlisted private repository was read")
	}
	connects, _, _, gitHub, bearers, profiles, services := rig.snapshot()
	if len(connects) != 0 || len(profiles) != 0 || len(services) != 0 {
		t.Fatalf("unlisted reads opened tunnels %q and asked the broker for %q as %q, want neither", connects, profiles, services)
	}
	if len(gitHub) < 3 {
		t.Fatalf("GitHub saw %q, want the public reads and the refused private read", gitHub)
	}
	for _, seen := range bearers {
		if seen != "none" {
			t.Fatalf("GitHub saw authorizations %q on unlisted reads, want none", bearers)
		}
	}
}

func TestCodegraphSchedulerDoesNotRetryAListedReadTheAirlockRefuses(t *testing.T) {
	t.Parallel()
	rig := newAirlockRig(t)
	settings := rig.settings(t)
	settings[codegraphSetting+"PRIVATE_SOURCES"] = airlockTestListed + "," + airlockTestHidden
	backend := rig.backend(t, settings)
	if head, err := backend.Head(t.Context(), airlockSource(airlockTestHidden, airlockTestRepoID+1)); err == nil || head != "" {
		t.Fatalf("Head of a listed repository the airlock refuses = %q, %v; want an error", head, err)
	}
	_, _, refusals, gitHub, _, profiles, _ := rig.snapshot()
	if len(refusals) == 0 || !strings.Contains(refusals[0], "not allowed by the profile's rule") {
		t.Fatalf("the airlock refused %q, want the read outside the profile's allow list", refusals)
	}
	if len(gitHub) != 0 || len(profiles) != 1 {
		t.Fatalf("GitHub saw %q after the refusal and the broker %q: the read was retried another way", gitHub, profiles)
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
	if _, err := backend.PrepareBundle(t.Context(), request); err != nil {
		t.Fatalf("PrepareBundle of the listed source: %v", err)
	}
	wrong := request
	wrong.Source.RepositoryID++
	wrong.Bundle = &codegraphsched.SourceBundle{Bucket: backend.config.sourceBundleBucket, Object: codegraphsched.SourceBundleObjectName(wrong)}
	if _, err := backend.PrepareBundle(t.Context(), wrong); err == nil || !strings.Contains(err.Error(), "GitHub names repository ID") {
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
