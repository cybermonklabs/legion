//go:build linux

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const (
	pilotRepo         = "example-org/example-repo"
	pilotPath         = "/repos/" + pilotRepo
	pilotReadProfile  = "PILOT_READ"
	pilotWriteProfile = "PILOT_WRITE_CONTROL"
	pilotDirectToken  = "ghp_synthetic_writer_test_only"
	pilotSignedHost   = "logs.actions.githubusercontent.com"
	pilotWritePath    = pilotPath + "/statuses/" + proxyrulestest.GitHubCommitSHA
)

func TestGitHubSessionStockCLI(t *testing.T) {
	var binaries []string
	if root := os.Getenv("TEST_SRCDIR"); root != "" || githubSessionBazelFixture() {
		paths := filepath.SplitList(os.Getenv("GH_PILOT_TEST_RUNFILES"))
		if root == "" || len(paths) != 2 {
			t.Fatal("Bazel must supply TEST_SRCDIR and both stock gh runfiles in GH_PILOT_TEST_RUNFILES")
		}
		for _, path := range paths {
			if path = filepath.FromSlash(path); !filepath.IsLocal(path) {
				t.Fatalf("stock gh runfile %q is not relative to TEST_SRCDIR", path)
			}
			binaries = append(binaries, filepath.Join(root, path))
		}
	} else {
		binaries = filepath.SplitList(os.Getenv("GH_PILOT_TEST_BIN"))
		if len(binaries) == 0 {
			t.Skip("set GH_PILOT_TEST_BIN to the absolute paths of the stock GitHub CLI binaries")
		}
	}
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("the stock CLI proof requires a real PostgreSQL via BROKER_TEST_DATABASE_URL")
	}
	wantVersions := map[string]bool{"2.98.0": true, "2.106.0": true}
	for _, gh := range binaries {
		version, err := exec.CommandContext(t.Context(), gh, "--version").Output()
		if err != nil {
			t.Fatalf("read stock gh version: %v", err)
		}
		fields := strings.Fields(string(version))
		if len(fields) < 3 || fields[0] != "gh" || fields[1] != "version" || !wantVersions[fields[2]] {
			t.Fatalf("unexpected or duplicate stock gh version in %q", version)
		}
		delete(wantVersions, fields[2])
		t.Run(fields[2], func(t *testing.T) {
			testGitHubSessionStockCLI(t, gh)
		})
	}
	if len(wantVersions) != 0 {
		t.Fatalf("stock gh versions missing: %v", wantVersions)
	}
}

func testGitHubSessionStockCLI(t *testing.T, gh string) {
	rig, upstream, caFile := githubSessionBroker(t, nil)
	var trapRequests, trapConnects atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapRequests.Add(1)
		if r.Method == http.MethodConnect && r.Host == "api.github.com:443" {
			trapConnects.Add(1)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trap.Close()
	set := func(dir, token string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), gh, args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GH_CONFIG_DIR=" + dir, "GH_TOKEN=" + token,
			"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_TELEMETRY=false", "HTTPS_PROXY=" + trap.URL, "NO_PROXY="}
		body, err := cmd.CombinedOutput()
		return string(body), err
	}
	writerID, writerKey := rig.NewSession(t, rig.Operator)
	writer := &fileSigner{key: writerKey, enrollmentID: writerID}
	c := newClient(cipheraddr.New(rig.URL))
	writeGrant, err := githubSessionRelease(t.Context(), c, writer, pilotWriteProfile, []string{"https://github.com/" + pilotRepo}, "")
	if err != nil {
		t.Fatalf("get a distinct, valid write grant: %v", err)
	}
	writeTransport := pilotFixtureTransport(t, writeGrant)
	defer writeTransport.CloseIdleConnections()
	directTransport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: upstream.Authority().Pool(), ServerName: "api.github.com"}}
	defer directTransport.CloseIdleConnections()
	for _, row := range []struct {
		name, address, token string
		transport            http.RoundTripper
	}{
		{"explicit token", upstream.URL(), pilotDirectToken, directTransport},
		{"separate Airlock grant", "https://api.github.com", writeGrant.airlock.ProxyPassword, writeTransport},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, row.address+pilotWritePath, strings.NewReader(`{"state":"success","context":"pilot-control"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+row.token)
		answer, err := (&http.Client{Transport: row.transport, Timeout: 5 * time.Second}).Do(request)
		if err != nil {
			t.Fatalf("positive control %s could not write: %v", row.name, err)
		}
		answer.Body.Close()
		if answer.StatusCode != http.StatusCreated {
			t.Fatalf("positive control %s: got %d, want 201", row.name, answer.StatusCode)
		}
	}
	count := len(upstream.Requests())
	missing := githubSessionTestDir(t)
	noResponse := func() {
		t.Helper()
		out, err := set(missing, pilotDirectToken, "api", "--include", strings.TrimPrefix(pilotPath, "/"))
		if err == nil {
			t.Fatal("stock gh succeeded without a relay")
		}
		if resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(out)), nil); err == nil {
			resp.Body.Close()
			t.Fatalf("no-socket control got an HTTP response: %d", resp.StatusCode)
		}
	}
	noResponse()
	if requests, connects := trapRequests.Load(), trapConnects.Load(); requests != 1 || connects != 1 {
		t.Fatalf("no-override control got %d proxy requests and %d API CONNECTs, want one API CONNECT", requests, connects)
	}
	socket := filepath.Join(missing, githubSessionSocket)
	config := fmt.Sprintf("version: '1'\nhttp_unix_socket: %q\ntelemetry: disabled\n", socket)
	if err := os.WriteFile(filepath.Join(missing, "config.yml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("no-socket control found a socket path: %v", err)
	}
	noResponse()
	if n := trapRequests.Load(); n != 1 {
		t.Fatalf("configured missing socket fell back to the CONNECT trap: %d requests, want the one control request", n)
	}
	if len(upstream.Requests()) != count {
		t.Fatal("no socket control reached the stand")
	}
	t.Log("no socket override reached the non-forwarding CONNECT trap; configuring a missing socket did not")
	id, key := rig.NewSession(t, rig.Operator)
	readGrant, err := githubSessionRelease(t.Context(), c, &fileSigner{key: key, enrollmentID: id}, pilotReadProfile, []string{"https://github.com/" + pilotRepo}, "")
	if err != nil {
		t.Fatal(err)
	}
	readTransport := pilotFixtureTransport(t, readGrant)
	defer readTransport.CloseIdleConnections()
	for _, row := range []struct{ method, path string }{
		{http.MethodPost, pilotWritePath},
		{http.MethodGet, "/repos/example-org/not-the-pilot-repo"},
	} {
		r, err := http.NewRequestWithContext(t.Context(), row.method, "https://api.github.com"+row.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+readGrant.airlock.ProxyPassword)
		answer, err := (&http.Client{Transport: readTransport, Timeout: 5 * time.Second}).Do(r)
		if err != nil {
			t.Fatalf("broker refusal control did not reach the broker: %v", err)
		}
		answer.Body.Close()
		if answer.StatusCode != http.StatusForbidden || len(upstream.Requests()) != count {
			t.Fatalf("independent read-profile control for %s %s: got %d or upstream traffic; want 403 with no stand request", row.method, row.path, answer.StatusCode)
		}
	}
	t.Log("the broker independently refused the same status write and an off-target read")
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSession(t, rig.URL, writeKeyDir(t, key, id), dir, pilotReadProfile, "SSL_CERT_FILE="+caFile)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = cmd.Wait()
		t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
	}
	probe := func(token, method, path string) (int, http.Header, error) {
		t.Helper()
		out, runErr := set(dir, token, "api", "--include", "--method", method, strings.TrimPrefix(path, "/"))
		resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(out)), nil)
		if err != nil {
			t.Fatalf("stock gh sent no HTTP status for %s: %v", method, runErr)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header, runErr
	}
	for _, token := range []string{pilotDirectToken, writeGrant.airlock.ProxyPassword} {
		if status, _, err := probe(token, http.MethodGet, pilotPath); status != http.StatusForbidden || err == nil {
			t.Fatalf("wrong-token read: HTTP %d, want 403 and nonzero CLI exit (got %v)", status, err)
		}
	}
	for _, token := range []string{"", pilotDirectToken, writeGrant.airlock.ProxyPassword} {
		status, headers, err := probe(token, http.MethodPost, pilotWritePath)
		if status != http.StatusMethodNotAllowed || headers.Get("Allow") != "GET, HEAD" || err == nil {
			t.Fatalf("pilot write: HTTP %d, want local 405 with Allow: GET, HEAD and nonzero CLI exit (got %v)", status, err)
		}
	}
	if len(upstream.Requests()) != count {
		t.Fatal("a refused pilot request reached the stand")
	}
	t.Log("controls: both writer identities returned 201 outside the relay; no pilot write, wrong token or missing socket reached the stand")
	for range 2 {
		if result, err := set(dir, "", "api", strings.TrimPrefix(pilotPath, "/")); err != nil || strings.TrimSpace(result) != `{"marker":"pilot read"}` {
			t.Fatalf("observer read: %q, %v", result, err)
		}
	}
	seen := upstream.Requests()[count:]
	if len(seen) != 2 || seen[0].Header.Get("Authorization") == "" || seen[0].Header.Get("Authorization") != seen[1].Header.Get("Authorization") ||
		seen[0].Header.Get("If-None-Match") != "" || seen[1].Header.Get("If-None-Match") != `"pilot-etag"` {
		t.Fatal("stand did not receive two reads under the same credential with a validator on the repeat alone")
	}
	downloadProbe := func(query string) {
		t.Helper()
		client := socketGitHubSessionClient(dir)
		res, err := client.Get("http://" + pilotSignedHost + "/fixture/log?" + query)
		if err != nil {
			t.Fatalf("storage refusal did not reach the socket: %v", err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("storage refusal got %d, want 403", res.StatusCode)
		}
	}
	downloadProbe("signature=fixture")
	t.Log("stand returned 200 and then 304 to the same credential; both CLI reads received the original body")
	if result, err := set(dir, "", "api", strings.TrimPrefix(pilotPath, "/")+"/actions/jobs/1/logs"); err != nil || strings.TrimSpace(result) != "signed log body" {
		t.Fatalf("signed log download: %q, %v", result, err)
	}
	seen = upstream.Requests()[count+2:]
	if len(seen) != 2 || seen[0].Header.Get("Authorization") == "" || seen[1].Host != pilotSignedHost || seen[1].Header.Get("Authorization") != "" {
		t.Fatal("signed log did not reach the storage host without a credential")
	}
	downloadProbe("signature=changed")
	t.Log("no storage request reached the stand before an approved redirect or with a modified signed URL")
	t.Log("signed log download reached the storage host without Authorization")
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("close supervisor pipe: %v: %s", err, diagnostics)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("after shutdown runtime directory has %d entries: %v", len(files), err)
	}
	if n := len(upstream.Requests()); n != count+4 {
		t.Fatalf("shutdown: %d total upstream requests; want %d", n, count+4)
	}
	if n := trapRequests.Load(); n != 1 {
		t.Fatalf("stock gh made an extra CONNECT trap request with the relay configured: %d", n)
	}
}

func pilotFixtureTransport(t *testing.T, grant githubSessionGrant) *http.Transport {
	t.Helper()
	address, err := airlockProxyURL(grant.airlock)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL, err := url.Parse(address)
	if err != nil {
		t.Fatal("parse the fixture proxy URL")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(grant.airlock.CACertificate)) {
		t.Fatal("load the fixture grant roots")
	}
	return githubSessionTransport(proxyURL, roots)
}

func githubSessionBroker(t *testing.T, observe func(*http.Request)) (*ciphertest.Rig, *proxyrulestest.Service, string) {
	rig, upstream, _, caFile := githubSessionBrokerWithRole(t, observe, "", nil)
	return rig, upstream, caFile
}

// githubSessionRoleSource is the github-installations secret a role profile of
// githubSessionRoleProfiles may be served from: example-org's token, which a minter outside the
// broker already made and stored, so serving it asks GitHub nothing.
const githubSessionRoleSource = "ROLE_INSTALLATIONS"

const githubSessionRoleAppID = 42

// githubSessionRoleProfiles is a profiles file of one role profile, TESTER_GITHUB of the tester
// role, served from source with permissions.
func githubSessionRoleProfiles(source, permissions string) string {
	return policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]}]`,
		`{"name":"TESTER_GITHUB","source":"`+source+`","tier":"agent","requesters":["legion-daemon"],"sessionPrincipal":{"role":"tester"},"github":{"value":"installations","accounts":["example-org"],"permissions":`+permissions+`},"allow":[{"method":"GET","pathPrefix":"`+pilotPath+`"}]}`)
}

// githubSessionBrokerWithRole is the broker, the GitHub API stand-in and the CA file its clients
// trust, and mint, the stand-in the GitHub App minter asks for installations and tokens. With
// role, a profiles file of a role profile, it serves that file instead of the pilot's, and
// githubSessionRoleSource beside the pilot's Apps.
func githubSessionBrokerWithRole(t *testing.T, observe func(*http.Request), role string, grantSource func(*requests.Machine) proxy.GrantSource) (rig *ciphertest.Rig, upstream, mint *proxyrulestest.Service, caFile string) {
	t.Helper()
	standOptions := proxyrulestest.GitHubOptions{
		Installations:  map[string]int64{"example-org": 7},
		Repositories:   map[string][]string{"example-org": {"example-repo"}},
		Permissions:    map[string]map[string]string{"example-org": {"actions": "read", "metadata": "read", "statuses": "write"}},
		DistinctTokens: true,
	}
	stand := proxyrulestest.NewGitHubStand(standOptions)
	mint, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mint.Close)
	mint.AnswerWith(stand.Answer)
	upstream, err = proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{"api.github.com", pilotSignedHost}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(upstream.Close)
	var firstAuth atomic.Pointer[string]
	upstream.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		auth := seen.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == pilotWritePath:
			if auth == "Bearer "+pilotDirectToken {
				w.WriteHeader(http.StatusCreated)
			} else {
				return stand.Answer(w, r, seen)
			}
		case r.Method == http.MethodGet && r.URL.Path == pilotPath && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			firstAuth.CompareAndSwap(nil, &auth)
			if auth == *firstAuth.Load() && r.Header.Get("If-None-Match") == `"pilot-etag"` {
				w.WriteHeader(http.StatusNotModified)
				return true
			}
			w.Header().Set("ETag", `"pilot-etag"`)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"marker":"pilot read"}`)
		case r.Method == http.MethodGet && r.URL.Path == pilotPath+"/actions/jobs/1/logs" && strings.HasPrefix(auth, "Bearer ghs_standin_"):
			w.Header().Set("Location", "https://"+pilotSignedHost+"/fixture/log?signature=fixture")
			w.WriteHeader(http.StatusFound)
		case r.Method == http.MethodGet && r.Host == pilotSignedHost && r.URL.RequestURI() == "/fixture/log?signature=fixture" && auth == "":
			io.WriteString(w, "signed log body")
		default:
			http.Error(w, "the stand refused the request", http.StatusForbidden)
		}
		return true
	})
	caFile, _, err = upstream.Authority().WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const source = "PILOT_APP"
	const controlSource = "PILOT_CONTROL_APP"
	profiles := policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]}]`,
		`{"name":"PILOT_READ","source":"`+source+`","github":{"value":"token","accounts":["example-org"],"repositories":["`+pilotRepo+`"],"permissions":{"actions":"read","metadata":"read"}},"allow":[{"method":"GET","pathPrefix":"`+pilotPath+`"},{"method":"HEAD","pathPrefix":"`+pilotPath+`"}]}`,
		`{"name":"PILOT_WRITE_CONTROL","source":"`+controlSource+`","github":{"value":"token","accounts":["example-org"],"repositories":["`+pilotRepo+`"],"permissions":{"statuses":"write","metadata":"read"}},"allow":[{"method":"POST","pathPrefix":"`+pilotWritePath+`"}]}`)
	if role != "" {
		profiles = role
	}
	var observers []ciphertest.Option
	if observe != nil {
		observers = append(observers, ciphertest.WithObserver(observe))
	}
	if role != "" {
		observers = append(observers, ciphertest.WithPolicyServices("legion-daemon"))
	}
	app := secrets.GitHubApp{Base: mint.URL()}
	installations := secrets.GitHubInstallations{}
	rig = ciphertest.NewRig(t, append(observers, ciphertest.WithProfiles(profiles), ciphertest.WithMinters(map[string]requests.TypeMinter{
		policy.TypeGitHubApp:           {Mint: app.Mint, Metadata: app.Metadata},
		policy.TypeGitHubInstallations: {Mint: installations.Mint, Metadata: installations.Metadata},
	}), ciphertest.WithAirlock(func(machine *requests.Machine) {
		if role != "" {
			machine.ServicesByAccount = map[string]string{ciphertest.WorkerAccount: "legion-daemon"}
		}
		authority, err := proxyrulestest.NewAuthority("test broker CA")
		if err != nil {
			t.Fatal(err)
		}
		cert, key, err := authority.WriteFiles(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ca, err := proxy.NewAuthority(cert, key, proxy.AuthorityOptions{})
		if err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		machine.AirlockProxyURL, machine.ProxyRoots = "http://"+listener.Addr().String(), ca.ReleaseRoots
		var source proxy.GrantSource = machine
		if grantSource != nil {
			source = grantSource(machine)
		}
		server := proxy.New(proxy.Options{Grants: source, CA: ca, UpstreamRoots: upstream.Authority().Pool(),
			Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != "api.github.com" && host != pilotSignedHost {
					return nil, &net.DNSError{Err: "not in the test stand", Name: host}
				}
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			},
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Addr())
			},
		})
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
		})
	}))...)
	owner := rig.Operator
	if role != "" {
		owner = policy.OwnerShared
	}
	for _, name := range []string{source, controlSource} {
		app := policytest.Narrowed(policytest.Proxied(policytest.TypeSecret(name, owner, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
		app.Tags[policy.TagGitHubOwners] = "example-org"
		rig.Secrets.Put(app)
		if status, body := rig.Reread(t, name); status != http.StatusOK {
			t.Fatalf("read test profile source: %d %s", status, body)
		}
	}
	if role != "" {
		stored, err := json.Marshal(map[string]any{"shapeVersion": 1, "app_id": githubSessionRoleAppID, "installations": map[string]any{"example-org": map[string]any{
			"installation_id": 7, "token": "ghs_standin_stored_role_token", "expires_at": time.Now().Add(50 * time.Minute).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"actions": "read", "metadata": "read"}, "repository_selection": "all",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		installs := policytest.Narrowed(policytest.Proxied(policytest.TypeSecret(githubSessionRoleSource, owner, policy.TierAgent, policy.TypeGitHubInstallations, string(stored)), "github"))
		installs.Tags[policy.TagGitHubOwners] = "example-org"
		rig.Secrets.Put(installs)
		if status, body := rig.Reread(t, githubSessionRoleSource); status != http.StatusOK {
			t.Fatalf("read the role profile's installations source: %d %s", status, body)
		}
	}
	return rig, upstream, mint, caFile
}

type githubSessionRollingGrantSource struct {
	proxy.GrantSource
	rolled  atomic.Pointer[requests.Machine]
	refused chan<- error
}

func (s *githubSessionRollingGrantSource) AirlockConnection(ctx context.Context, password string) (requests.AirlockConnection, error) {
	if machine := s.rolled.Load(); machine != nil {
		conn, err := machine.AirlockConnection(ctx, password)
		s.refused <- err
		return conn, err
	}
	return s.GrantSource.AirlockConnection(ctx, password)
}

// githubSessionRoleWorker enrolls a Legion tester pod through the daemon's launcher credential,
// sets its role step to tester, and answers the key directory its helper signs with.
func githubSessionRoleWorker(t *testing.T, rig *ciphertest.Rig, appID int64) string {
	t.Helper()
	pods := podclient.Pods{T: t, Base: rig.URL, Context: t.Context(), HTTP: http.DefaultClient,
		Token: func(account, podUID string) string {
			if podUID == "" {
				return rig.MintAccountToken(t, account, time.Hour)
			}
			return rig.MintAccountPodToken(t, account, podUID, time.Hour)
		}}
	daemon := pods.LogIn("legion-daemon", ciphertest.DaemonAccount)
	worker := ciphertest.NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&worker.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	launcherCall := func(method, path string, body any) (int, []byte) {
		t.Helper()
		signed, err := proof.SignLauncher(daemon.Key, daemon.CredentialID, method, rig.URL+path, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return rig.Req(t, method, path, map[string]string{"Proof": signed}, body)
	}
	podUID := "worker-pod"
	status, body := launcherCall(http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "slot": "tester-g1", "thumbprint": thumbprint,
		"pod_token": rig.MintPodToken(t, podUID), "claim": "legion-example-example-1-tester",
	})
	var enrollment struct {
		ID string `json:"enrollment_id"`
	}
	if status != http.StatusCreated || json.Unmarshal(body, &enrollment) != nil || enrollment.ID == "" {
		t.Fatalf("enroll role worker = %d %s", status, body)
	}
	step := map[string]any{"step": "test-change", "role": "tester", "active": true}
	if appID != 0 {
		step["app_id"] = appID
	}
	if status, body := launcherCall(http.MethodPut, "/v1/enrollments/"+enrollment.ID+"/github-role-step", step); status != http.StatusNoContent {
		t.Fatalf("set worker role = %d %s", status, body)
	}
	return writeKeyDir(t, worker, enrollment.ID)
}

// requireRoleGitHubRequests fails t unless GitHub's API stand-in saw api requests and the App's
// stand-in, which serves its installation listing and its tokens, saw none.
func requireRoleGitHubRequests(t *testing.T, upstream, mint *proxyrulestest.Service, api int) {
	t.Helper()
	var asked []string
	for _, seen := range mint.Requests() {
		asked = append(asked, seen.Method+" "+seen.Path)
	}
	if n := len(upstream.Requests()); n != api || len(asked) != 0 {
		t.Fatalf("GitHub's API saw %d requests, want %d; the App's installations and tokens saw %d, want none: %q", n, api, len(asked), asked)
	}
}

func TestGitHubSessionExitsOnTheFirstRefusalAfterARoleProfileEdit(t *testing.T) {
	const profileName = "TESTER_GITHUB"
	refused := make(chan error, 8)
	source := &githubSessionRollingGrantSource{refused: refused}
	rig, upstream, mint, ca := githubSessionBrokerWithRole(t, nil, githubSessionRoleProfiles(githubSessionRoleSource, `{"metadata":"read","actions":"read"}`),
		func(machine *requests.Machine) proxy.GrantSource {
			source.GrantSource = machine
			return source
		})
	keyDir := githubSessionRoleWorker(t, rig, githubSessionRoleAppID)
	requireRoleGitHubRequests(t, upstream, mint, 0)
	dir := githubSessionTestDir(t)
	cmd, ready, _, diagnostics := startGitHubSession(t, rig.URL, keyDir, dir, githubSessionAlias, "SSL_CERT_FILE="+ca)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = cmd.Wait()
		t.Fatalf("role helper was not ready: %q, %v: %s", line, err, diagnostics)
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
	if !ok {
		t.Fatal("the helper wrote no socket credential")
	}
	client := socketGitHubSessionClient(dir)
	read := func() (int, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://api.github.com"+pilotPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "token "+strings.TrimSpace(sentinel))
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		_, err = io.Copy(io.Discard, res.Body)
		return res.StatusCode, err
	}
	if status, err := read(); status != http.StatusOK || err != nil {
		t.Fatalf("the original profile did not authorize the helper's read: %d, %v", status, err)
	}
	requireRoleGitHubRequests(t, upstream, mint, 1)
	before := rig.Policy.Get().Secrets[profileName].ProfileDigest
	next := policytest.Roll(t, rig.Policy, rig.Secrets, rig.Store, githubSessionRoleProfiles(githubSessionRoleSource, `{"metadata":"read"}`), "legion-daemon")
	if after := next.Get().Secrets[profileName].ProfileDigest; before == "" || after == "" || before == after {
		t.Fatal("the edited profile did not change the active policy's profile digest")
	}
	source.rolled.Store(&requests.Machine{Store: rig.Store, Policy: next, Secrets: rig.Secrets})
	if status, err := read(); status != http.StatusBadGateway || err != nil {
		t.Fatalf("the original helper read after the edit = %d, %v", status, err)
	}
	requireRoleGitHubRequests(t, upstream, mint, 1)
	select {
	case err := <-refused:
		if !errors.Is(err, requests.ErrGrantNotLive) {
			t.Fatalf("the edited policy answered %v, want a grant refusal", err)
		}
	default:
		t.Fatal("the helper did not reach the proxy's rolled policy")
	}

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		if cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("the helper exited %d after the broker refusal: %v, %s", cmd.ProcessState.ExitCode(), err, diagnostics)
		}
	case <-time.After(4 * time.Second):
		status, err := read()
		_ = cmd.Process.Kill()
		<-exited
		t.Fatalf("the helper stayed alive after the first grant refusal and answered the next read with %d (%v)", status, err)
	}
	if status, err := read(); status != 0 || err == nil {
		t.Fatalf("after the helper exited, its socket answered %d, %v", status, err)
	}
}

// TestGitHubSessionLeavesAnAppKeyRoleOnTheOwnerRoute: a role profile served from a GitHub App key
// would ask GitHub for the App's installations at the release and for a token at the first call,
// which the worker's owner credential route does not. The broker refuses its session
// GITHUB_SESSION_PROFILE_ABSENT, the helper reports legacy, and neither stand-in is asked anything.
func TestGitHubSessionLeavesAnAppKeyRoleOnTheOwnerRoute(t *testing.T) {
	rig, upstream, mint, ca := githubSessionBrokerWithRole(t, nil, githubSessionRoleProfiles("PILOT_APP", `{"metadata":"read","actions":"read"}`), nil)
	keyDir := githubSessionRoleWorker(t, rig, 0)
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSession(t, rig.URL, keyDir, dir, githubSessionAlias, "SSL_CERT_FILE="+ca)
	line, err := io.ReadAll(ready)
	_ = stop.Close()
	waitErr := cmd.Wait()
	if err != nil || string(line) != "legacy\n" || cmd.ProcessState.ExitCode() != 0 {
		t.Errorf("the App key role's helper = %q (%v), exit %d (%v), want legacy and exit 0: %s", line, err, cmd.ProcessState.ExitCode(), waitErr, diagnostics)
	}
	requireRoleGitHubRequests(t, upstream, mint, 0)
}

func TestGitHubSessionRoleRoutingRefusalsCostNoGitHubRequests(t *testing.T) {
	profiles := policytest.KindsFileOf(`[{"name":"github","hosts":["api.github.com"],"ways":["mint"]}]`,
		`{"name":"TESTER_GITHUB","source":"`+githubSessionRoleSource+`","tier":"agent","requesters":["legion-daemon"],"sessionPrincipal":{"role":"tester"},"github":{"value":"installations","accounts":["example-org"],"permissions":{"metadata":"read","actions":"read"}},"allow":[{"method":"GET","pathPrefix":"`+pilotPath+`"},{"method":"GET","pathPrefix":"/repositories"},{"method":"GET","pathExact":"/rate_limit"},{"method":"POST","pathExact":"/graphql"}]}`)
	rig, upstream, mint, ca := githubSessionBrokerWithRole(t, nil, profiles, nil)
	keyDir := githubSessionRoleWorker(t, rig, githubSessionRoleAppID)
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSession(t, rig.URL, keyDir, dir, githubSessionAlias, "SSL_CERT_FILE="+ca)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = stop.Close()
		_ = cmd.Wait()
		t.Fatalf("role helper was not ready: %q, %v: %s", line, err, diagnostics)
	}
	defer func() {
		_ = stop.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("stop role helper: %v: %s", err, diagnostics)
		}
	}()
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
	if !ok {
		t.Fatal("the helper wrote no socket credential")
	}
	client := socketGitHubSessionClient(dir)
	requireRoleGitHubRequests(t, upstream, mint, 0)
	for _, row := range []struct {
		name, method, path, body, wantCode string
	}{
		{
			name: "comment", method: http.MethodPost, path: "/graphql", wantCode: "GITHUB_ACCOUNT_NEEDS_LOOKUP",
			body: `{"query":"mutation AddComment($input:AddCommentInput!){addComment(input:$input){clientMutationId}}","variables":{"input":{"subjectId":"PR_kwDOcT-zys4AAAAB","body":"fixture"}}}`,
		},
		{
			name: "review", method: http.MethodPost, path: "/graphql", wantCode: "GITHUB_ACCOUNT_NEEDS_LOOKUP",
			body: `{"query":"mutation AddPullRequestReview($input:AddPullRequestReviewInput!){addPullRequestReview(input:$input){clientMutationId}}","variables":{"input":{"pullRequestId":"PR_kwDOcT-zys4AAAAB","event":"APPROVE"}}}`,
		},
		{
			name: "edit", method: http.MethodPost, path: "/graphql", wantCode: "GITHUB_ACCOUNT_NEEDS_LOOKUP",
			body: `{"query":"mutation UpdatePullRequest($input:UpdatePullRequestInput!){updatePullRequest(input:$input){clientMutationId}}","variables":{"input":{"pullRequestId":"PR_kwDOcT-zys4AAAAB","title":"fixture"}}}`,
		},
		{name: "numeric id", method: http.MethodGet, path: "/repositories/1900000202", wantCode: "GITHUB_ACCOUNT_NEEDS_LOOKUP"},
		{name: "rate limit", method: http.MethodGet, path: "/rate_limit", wantCode: "GITHUB_ACCOUNT_UNNAMED"},
		{name: "viewer", method: http.MethodPost, path: "/graphql", body: `{"query":"{viewer{login}}"}`, wantCode: "GITHUB_ACCOUNT_UNNAMED"},
		{name: "owner and repository", method: http.MethodGet, path: pilotPath},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(upstream.Requests())
			req, err := http.NewRequestWithContext(t.Context(), row.method, "http://api.github.com"+row.path, strings.NewReader(row.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "token "+strings.TrimSpace(sentinel))
			req.Header.Set("Content-Type", "application/json")
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			_, _ = io.Copy(io.Discard, res.Body)
			wantStatus, wantMarker, wantRequests := http.StatusBadRequest, "1", 0
			if row.wantCode == "" {
				wantStatus, wantMarker, wantRequests = http.StatusOK, "", 1
			}
			marker, code := res.Header.Get("X-Legion-GitHub-Owner-Route"), res.Header.Get("Cipher-Proxy-Code")
			if res.StatusCode != wantStatus || marker != wantMarker || code != row.wantCode {
				t.Errorf("status %d, marker %q, code %q; want %d, marker %q, code %q", res.StatusCode, marker, code, wantStatus, wantMarker, row.wantCode)
			}
			requireRoleGitHubRequests(t, upstream, mint, before+wantRequests)
		})
	}
}

func TestGitHubSessionRenewsOrStopsAtExpiry(t *testing.T) {
	type relayGrant struct {
		id      string
		expires time.Time
		finite  bool
	}
	for _, mode := range []string{"renew", "revoke", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			replaced := make(chan string, 4)
			var stand atomic.Pointer[ciphertest.Rig]
			var shortened atomic.Bool
			released := make(chan relayGrant, 1)
			shorten := func(r *http.Request, grantID string) {
				var held *time.Time
				var expires time.Time
				if err := stand.Load().Store.Pool.QueryRow(r.Context(),
					`with held as (select expires_at from grants where id = $1)
					update grants set expires_at = now() + interval '6 seconds' where id = $1
					returning (select expires_at from held), expires_at`, grantID).Scan(&held, &expires); err != nil {
					t.Errorf("shorten the relay's grant: %v", err)
					return
				}
				released <- relayGrant{id: grantID, expires: expires, finite: held != nil}
			}
			rig, upstream, ca := githubSessionBroker(t, func(r *http.Request) {
				if r.Method != http.MethodPost {
					return
				}
				if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/grants/"); ok {
					if grantID, ok := strings.CutSuffix(rest, "/values"); ok && shortened.CompareAndSwap(false, true) {
						shorten(r, grantID)
					}
					return
				}
				if r.URL.Path != "/v1/requests" {
					return
				}
				before, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(before)))
				var body struct {
					Replaces string `json:"replaces"`
				}
				if err := json.Unmarshal(before, &body); err != nil {
					t.Error(err)
				}
				if body.Replaces != "" {
					replaced <- body.Replaces
					if mode == "deadline" {
						<-r.Context().Done()
					}
				}
			})
			stand.Store(rig)
			id, key := rig.NewSession(t, rig.Operator)
			keyDir := writeKeyDir(t, key, id)
			signer := &fileSigner{key: key, enrollmentID: id}
			c := newClient(cipheraddr.New(rig.URL))
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSession(t, rig.URL, keyDir, dir, pilotReadProfile, "SSL_CERT_FILE="+ca)
			if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
				_ = cmd.Wait()
				t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
			}
			var first relayGrant
			select {
			case first = <-released:
			default:
				t.Fatal("the relay signalled readiness with no release the stand shortened")
			}
			if !first.finite {
				t.Fatal("initial finite grant: the broker gave the relay's grant no expiry")
			}
			expires := first.expires
			hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
			if err != nil {
				t.Fatal(err)
			}
			_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
			if !ok {
				t.Fatal("the CLI config has no sentinel")
			}
			client := socketGitHubSessionClient(dir)
			read := func(ctx context.Context) (int, error) {
				r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://api.github.com"+pilotPath, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "token "+strings.TrimSpace(sentinel))
				got, err := client.Do(r)
				if err != nil {
					return 0, err
				}
				_, _ = io.Copy(io.Discard, got.Body)
				got.Body.Close()
				return got.StatusCode, nil
			}
			if status, err := read(t.Context()); status != http.StatusOK || err != nil {
				t.Fatalf("first grant did not carry a read: %d, %v", status, err)
			}
			if mode == "revoke" {
				t.Setenv("OMP_SESSION_ID", "receiver-test-session")
				t.Setenv("CODEX_THREAD_ID", "")
				if err := c.RevokeGrant(t.Context(), signer, first.id); err != nil {
					t.Fatal(err)
				}
				if status, err := read(t.Context()); status != http.StatusBadGateway || err != nil || len(upstream.Requests()) != 1 {
					t.Fatalf("revoked read: status=%d, error=%v, stand requests=%d; want 502 and no added stand request", status, err, len(upstream.Requests()))
				}
				if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 1 {
					t.Fatalf("revoked session exit=%d, want 1: %v", cmd.ProcessState.ExitCode(), err)
				}
				if !time.Now().Before(expires) || len(replaced) != 0 {
					t.Fatal("the helper tried to renew the revoked grant before exiting")
				}
				return
			}
			type exitObservation struct {
				at   time.Time
				code int
			}
			var exits <-chan exitObservation
			if mode == "deadline" {
				result := make(chan exitObservation, 1)
				waited := make(chan struct{})
				go func() {
					_ = cmd.Wait()
					result <- exitObservation{time.Now(), cmd.ProcessState.ExitCode()}
					close(waited)
				}()
				t.Cleanup(func() {
					_ = cmd.Process.Kill()
					<-waited
				})
				exits = result
			}
			select {
			case id := <-replaced:
				if id != first.id {
					t.Fatal("the successor did not name the current grant")
				}
			case outcome := <-exits:
				t.Fatalf("unrenewable session exited before its successor request: exit=%d", outcome.code)
			case <-time.After(time.Until(expires) + time.Second):
				t.Fatal("the relay did not request a successor before expiration")
			}
			if mode == "deadline" {
				live, cancel := context.WithDeadline(t.Context(), expires)
				status, err := read(live)
				cancel()
				seen := upstream.Requests()
				if status != http.StatusOK || err != nil || !time.Now().Before(expires) || len(seen) != 2 ||
					seen[0].Header.Get("Authorization") == "" || seen[0].Header.Get("Authorization") != seen[1].Header.Get("Authorization") {
					t.Fatalf("current grant did not carry a second read before the deadline while the successor was outstanding: status=%d, error=%v, stand requests=%d", status, err, len(seen))
				}
				t.Log("the original grant carried a read while the successor request was outstanding")
				latest := expires.Add(3 * time.Second)
				select {
				case outcome := <-exits:
					if outcome.at.Before(expires) {
						t.Fatalf("unrenewable session exited before the grant deadline: exit=%d, early by %s", outcome.code, expires.Sub(outcome.at))
					}
					if outcome.at.After(latest) {
						t.Fatalf("unrenewable session exited %s after its deadline, outside the shutdown bound", outcome.at.Sub(expires))
					}
					if outcome.code != 1 {
						t.Fatalf("unrenewable session exit=%d, want 1", outcome.code)
					}
					t.Logf("the relay exited with failure %s after its grant deadline", outcome.at.Sub(expires))
				case <-time.After(time.Until(latest)):
					t.Fatal("unrenewable session did not exit within the shutdown bound at the deadline")
				}
				if status, err := read(t.Context()); status != 0 || err == nil {
					t.Fatalf("a stale socket still answered %d, %v", status, err)
				}
				return
			}
			if delay := time.Until(expires) + 100*time.Millisecond; delay > 0 {
				<-time.After(delay)
			}
			if status, err := read(t.Context()); status != http.StatusOK || err != nil {
				t.Fatalf("no read after the original grant expired: %d, %v", status, err)
			}
			current, _, err := c.Self(t.Context(), signer)
			if err != nil || len(current.Grants) != 1 || slices.ContainsFunc(current.Grants, func(g Grant) bool { return g.GrantID == first.id }) {
				t.Fatalf("the live grant after renewal is not the successor: count %d, %v", len(current.Grants), err)
			}
			if err := stop.Close(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("close after renewal: %v, %s", err, diagnostics)
			}
		})
	}
}
