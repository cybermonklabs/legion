//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testtmp"
)

func TestGitHubSessionRequiresAPrivateRuntimeDirectory(t *testing.T) {
	var callCount atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		http.NotFound(w, r)
	}))
	defer broker.Close()
	keyDir := newKeyDir(t)
	parent := githubSessionTestDir(t)
	private := filepath.Join(parent, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	unsafe := filepath.Join(parent, "unsafe")
	if err := os.Mkdir(unsafe, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(unsafe, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0777); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, path string }{
		{"symlink", filepath.Join(parent, "link")},
		{"occupied", private},
		{"missing", filepath.Join(parent, "missing")},
		{"unsafe ancestor", filepath.Join(unsafe, "child")},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "symlink" {
				if err := os.Symlink(private, row.path); err != nil {
					t.Fatal(err)
				}
			}
			if row.name == "occupied" {
				if err := os.WriteFile(filepath.Join(private, "hosts.yml"), []byte("keep me"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd, ready, stop, diagnostics := startGitHubSessionAt(t, broker.URL, keyDir, parent, row.path, "PILOT_READ")
			defer stop.Close()
			assertGitHubSessionRefused(t, cmd, ready, 2)
			assertOneGitHubSessionDiagnostic(t, diagnostics.String())
			if row.name == "unsafe ancestor" && !strings.Contains(diagnostics.String(), "an ancestor can be replaced") {
				t.Fatalf("did not report the unsafe ancestor: %s", diagnostics)
			}
			if calls := callCount.Load(); calls != 0 {
				t.Fatalf("invalid runtime directory reached the broker: %d calls", calls)
			}
		})
	}
	if data, err := os.ReadFile(filepath.Join(private, "hosts.yml")); err != nil || string(data) != "keep me" {
		t.Fatalf("occupied config was changed: %q, %v", data, err)
	}
}

func TestGitHubSessionDoesNotStartWithoutAnAirlockGrant(t *testing.T) {
	const grantID = "11111111-1111-4111-8111-111111111111"
	var callCount atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		switch r.URL.Path {
		case "/v1/requests":
			writeJSON(w, map[string]any{"request_id": "pilot-request", "state": "granted", "grant_id": grantID})
		case "/v1/grants/" + grantID + "/values":
			writeJSON(w, map[string]any{"values": map[string]string{"PILOT_READ": "fixture-literal-not-an-airlock-credential"},
				"locations": []string{"https://github.com/example-org/example-repo"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer broker.Close()
	dir := githubSessionTestDir(t)
	cmd, ready, stop, _ := startGitHubSession(t, broker.URL, newKeyDir(t), dir, "PILOT_READ")
	defer stop.Close()
	assertGitHubSessionRefused(t, cmd, ready, 1)
	if calls := callCount.Load(); calls != 2 {
		t.Fatalf("unusable-release case made %d broker calls, want request and release", calls)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("unusable release left %d runtime entries: %v", len(files), err)
	}
}

func assertGitHubSessionRefused(t *testing.T, cmd *exec.Cmd, ready *os.File, exit int) {
	t.Helper()
	if line, err := io.ReadAll(ready); err != nil || len(line) != 0 {
		t.Fatalf("a refused relay signalled readiness: %q (%v)", line, err)
	}
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != exit {
		t.Fatalf("refused relay exit=%d, want %d: %v", cmd.ProcessState.ExitCode(), exit, err)
	}
}

func assertOneGitHubSessionDiagnostic(t *testing.T, text string) {
	t.Helper()
	if strings.Count(text, "\n") != 1 || !strings.HasSuffix(text, "\n") || strings.TrimSpace(text) == "" || len(text) >= 512 {
		t.Fatal("refusal did not produce one bounded diagnostic line")
	}
}

func TestGitHubSessionReportsUnreleasedGrantDecisions(t *testing.T) {
	const credential = "fixture-url-password-not-a-secret"
	const tail = "outside-the-diagnostic-bound"
	for _, row := range []struct {
		name         string
		state        string
		grantID      *string
		detail       *string
		dirtyAddress bool
		want         []string
		not          []string
	}{
		{name: "pending", state: "pending", grantID: new("do-not-release"), want: []string{"pending approval"}, not: []string{credential}},
		{name: "denied", state: "denied", detail: new("requester-not-listed"), want: []string{"denied", "requester-not-listed"}},
		{name: "denied dirty address", state: "denied", detail: new(credential), dirtyAddress: true, want: []string{"denied", "not printed"}, not: []string{credential}},
		{name: "denied bounded one-line reason", state: "denied", detail: new("requester-not-listed\n\x1b[31m" + strings.Repeat("x", 512) + tail), want: []string{"denied", "requester-not-listed"}, not: []string{"\x1b", tail}},
		{name: "granted without ID", state: "granted", want: []string{"grant ID"}},
		{name: "granted with malformed ID", state: "granted", grantID: new("not/an/id"), want: []string{"grant ID"}, not: []string{"not/an/id"}},
		{name: "granted with path-safe non-UUID", state: "granted", grantID: new("not-a-uuid"), want: []string{"grant ID"}, not: []string{"not-a-uuid"}},
		{name: "unrecognized state", state: credential, want: []string{"unexpected"}, not: []string{credential}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var requests atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/requests" {
					http.NotFound(w, r)
					return
				}
				writeJSON(w, RequestResult{RequestID: "pilot-request", State: row.state, GrantID: row.grantID, Detail: row.detail,
					ApproveURL: "https://approval.example/" + credential})
			}))
			defer broker.Close()
			address := broker.URL
			if row.dirtyAddress {
				address = strings.Replace(address, "://", "://fixture:"+credential+"@", 1)
			}
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSession(t, address, newKeyDir(t), dir, "PILOT_READ")
			defer stop.Close()
			assertGitHubSessionRefused(t, cmd, ready, 1)
			if n := requests.Load(); n != 1 {
				t.Fatalf("unreleased grant made %d broker calls, want the request alone", n)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("unreleased grant created runtime files: %d, %v", len(files), err)
			}
			text := diagnostics.String()
			for _, fragment := range row.not {
				if strings.Contains(text, fragment) {
					t.Fatal("unsafe broker text reached stderr")
				}
			}
			assertOneGitHubSessionDiagnostic(t, text)
			for _, fragment := range row.want {
				if !strings.Contains(text, fragment) {
					t.Fatalf("diagnostic did not report %q: %s", fragment, text)
				}
			}
		})
	}
}

func TestGitHubSessionFixtureRejectsUnsafeTempBase(t *testing.T) {
	parent := githubSessionTestDirWithRoom(t, filepath.Join(strings.Repeat("x", 24), githubSessionSocket))
	t.Setenv("TMPDIR", parent)
	rejected := testtmp.Dir(t, githubSessionSocket)
	if filepath.Dir(rejected) != parent {
		t.Fatal("control: the short-socket directory helper did not select the planted parent")
	}
	logGitHubSessionFixtureModes(t, "same candidate before chmod", rejected)
	owner := githubSessionTestAncestorOwner(parent)
	if owner != nil {
		if root, err := openGitHubSessionDir(rejected, nil); err == nil {
			root.Close()
			t.Fatal("control: the production check accepted an untrusted ancestor owner")
		}
	}
	root, err := openGitHubSessionDir(rejected, owner)
	if err != nil {
		t.Fatalf("control: the candidate with a private parent must be accepted: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0775); err != nil {
		t.Fatal(err)
	}
	logGitHubSessionFixtureModes(t, "rejected candidate", rejected)
	if root, err := openGitHubSessionDir(rejected, owner); err == nil {
		root.Close()
		t.Fatal("control: the relay accepted a group-writable non-sticky ancestor")
	}

	selected := githubSessionTestDir(t)
	logGitHubSessionFixtureModes(t, "selected fixture", selected)
	root, err = openGitHubSessionDir(selected, githubSessionTestAncestorOwner(selected))
	if err != nil {
		t.Fatalf("the selected fixture cannot start a relay: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
}

func logGitHubSessionFixtureModes(t *testing.T, label, dir string) {
	t.Helper()
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		uid, ok := fileOwner(info)
		if !ok {
			t.Fatal("the fixture path has no owner")
		}
		t.Logf("%s path=%q mode=%s uid=%d euid=%d", label, dir, info.Mode(), uid, os.Geteuid())
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

func githubSessionTestDir(t *testing.T) string {
	t.Helper()
	return githubSessionTestDirWithRoom(t, githubSessionSocket)
}

func githubSessionTestDirWithRoom(t *testing.T, longest string) string {
	t.Helper()
	var canonical string
	testtmp.WithoutAccepting(t, longest, "", func(candidate string) error {
		dir, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return err
		}
		if size := len(filepath.Join(dir, longest)); size > testtmp.MaxSocketPath {
			return fmt.Errorf("canonical socket path is %d bytes (limit %d)", size, testtmp.MaxSocketPath)
		}
		root, err := openGitHubSessionDir(dir, githubSessionTestAncestorOwner(dir))
		if err != nil {
			logGitHubSessionFixtureModes(t, "fixture candidate rejected", dir)
			return err
		}
		if err := root.Close(); err != nil {
			return err
		}
		canonical = dir
		return nil
	})
	return canonical
}

const (
	githubSessionBazelFixtureVar = "GITHUB_SESSION_BAZEL_FIXTURE"
	githubSessionSandboxChild    = "--github-session-sandbox-child"
)

func githubSessionTestAncestorOwner(fixture string) func(string, int) int {
	if !githubSessionBazelFixture() {
		return nil
	}
	base := filepath.Dir(fixture)
	euid := os.Geteuid()
	for path := base; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil
		}
		if uid, ok := fileOwner(info); ok && uid != 0 && uid != euid {
			break
		}
		if path == filepath.Dir(path) {
			return nil
		}
	}
	return func(path string, uid int) int {
		if uid != euid && (path == "/" || path == base || strings.HasPrefix(base, path+"/")) {
			return 0
		}
		return uid
	}
}

func githubSessionBazelFixture() bool {
	return os.Getenv(githubSessionBazelFixtureVar) == "1"
}

func init() {
	if len(os.Args) >= 3 && os.Args[1] == githubSessionSandboxChild {
		recordTLSTimeouts()
		args := append([]string{githubSessionForm}, os.Args[3:]...)
		os.Exit(runWithSessionAncestors(args, os.Stdout, os.Stderr, githubSessionTestAncestorOwner(os.Args[2])))
	}
}

func startGitHubSession(t *testing.T, broker, keyDir, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionAt(t, broker, keyDir, dir, dir, profile, extraEnv...)
}

func startGitHubSessionAt(t *testing.T, broker, keyDir, fixture, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionWith(t, false, broker, keyDir, fixture, dir, profile, extraEnv...)
}

// startGitHubSessionUnderOhMyPi starts the relay as startGitHubSession does, as a child of a
// process named omp, so that its session predicate takes it for an Oh My Pi harness.
func startGitHubSessionUnderOhMyPi(t *testing.T, broker, keyDir, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionWith(t, true, broker, keyDir, dir, dir, profile, extraEnv...)
}

func startGitHubSessionWith(t *testing.T, underOmp bool, broker, keyDir, fixture, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyWriter.Close()
	t.Cleanup(func() { _ = ready.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	args := []string{"--runtime-dir", dir, "--profile", profile, "--target", "example-org/example-repo", "--ready-fd", "3"}
	var program string
	var words []string
	if githubSessionTestAncestorOwner(fixture) != nil {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		program, words = self, append([]string{githubSessionSandboxChild, fixture}, args...)
	} else {
		program, words = buildAgentSecrets(t), append([]string{"github-session"}, args...)
	}
	if underOmp {
		program, words = ompShell(t), append([]string{"-c", githubSessionUnderOmp, "omp", program}, words...)
	}
	cmd := exec.CommandContext(ctx, program, words...)
	if underOmp {
		cmd.WaitDelay = 5 * time.Second
	}
	cmd.Env = append(cmd.Environ(), "HOME="+t.TempDir(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir)
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.ExtraFiles = []*os.File{readyWriter}
	r, stop, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	t.Cleanup(func() { _ = stop.Close() })
	cmd.Stdin = r
	diagnostics := new(bytes.Buffer)
	cmd.Stderr = diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd, ready, stop, diagnostics
}

// githubSessionUnderOmp is the script the shell named omp runs: it starts the relay as its child
// with its own standard input, closes its copy of the ready descriptor so that the relay alone
// holds it, and waits for the relay and exits with its status.
const githubSessionUnderOmp = `exec 4<&0; "$@" <&4 4<&- & exec 3>&- 4<&-; wait $!`

func socketGitHubSessionClient(dir string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "github.sock"))
		},
	}}
}

const githubSessionStandInGrant = "22222222-2222-4222-8222-222222222222"

// githubSessionStandIn is a broker that grants the relay a release through an Airlock proxy
// stand-in, and that proxy, which refuses every CONNECT. It keeps the session_id of each request
// as its JSON bytes, and the Proxy-Authorization of each CONNECT.
type githubSessionStandIn struct {
	broker   *httptest.Server
	proxy    net.Listener
	password string

	mu       sync.Mutex
	calls    []string
	sessions []string
	auths    []string
}

func newGitHubSessionStandIn(t *testing.T) *githubSessionStandIn {
	t.Helper()
	authority, err := proxyrulestest.NewAuthority("stand-in airlock of github-session")
	if err != nil {
		t.Fatal(err)
	}
	locations, err := record.TargetLocations([]string{"PILOT_READ"}, []string{"example-org/example-repo"})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	s := &githubSessionStandIn{proxy: proxy, password: capturePlaceholder(1)}
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			request, err := http.ReadRequest(bufio.NewReader(conn))
			if err == nil {
				s.mu.Lock()
				s.auths = append(s.auths, request.Header.Get("Proxy-Authorization"))
				s.mu.Unlock()
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = conn.Close()
		}
	}()
	s.broker = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/requests":
			var body struct {
				SessionID json.RawMessage `json:"session_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.sessions = append(s.sessions, string(body.SessionID))
			s.mu.Unlock()
			writeJSON(w, map[string]any{"request_id": "pilot-request", "state": "granted", "grant_id": githubSessionStandInGrant})
		case "POST /v1/grants/" + githubSessionStandInGrant + "/values":
			writeJSON(w, GrantValues{Values: map[string]string{}, Locations: locations, Airlock: &AirlockRelease{
				ProxyURL: "http://" + proxy.Addr().String(), CACertificate: string(authority.CertificatePEM()), ProxyPassword: s.password,
				Names: map[string]AirlockName{"PILOT_READ": {Value: s.password, Slots: map[string]string{"value": s.password}, Hosts: []string{githubSessionAPI}}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.broker.Close)
	return s
}

func (s *githubSessionStandIn) take() (calls, sessions, auths []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls, sessions, auths = s.calls, s.sessions, s.auths
	s.calls, s.sessions, s.auths = nil, nil, nil
	return calls, sessions, auths
}

// readThroughGitHubSession starts a relay with env, under a process named omp when underOmp,
// sends one read through its socket, which reaches the proxy stand-in, and stops it. It returns
// the session_id bytes of each broker request and the proxy user of each CONNECT.
func readThroughGitHubSession(t *testing.T, s *githubSessionStandIn, underOmp bool, env ...string) (sessions, users []string) {
	t.Helper()
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSessionWith(t, underOmp, s.broker.URL, newKeyDir(t), dir, dir, "PILOT_READ", env...)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = stop.Close()
		_ = cmd.Wait()
		t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
	if !ok {
		t.Fatal("the CLI config has no sentinel")
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+githubSessionAPI+"/repos/example-org/example-repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "token "+strings.TrimSpace(sentinel))
	answer, err := socketGitHubSessionClient(dir).Do(request)
	if err != nil {
		t.Fatalf("read through the relay: %v", err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusBadGateway {
		t.Fatalf("a read the proxy refused: HTTP %d, want 502", answer.StatusCode)
	}
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("close the relay: %v: %s", err, diagnostics)
	}
	_, sessions, auths := s.take()
	for _, auth := range auths {
		encoded, basic := strings.CutPrefix(auth, "Basic ")
		credential, err := base64.StdEncoding.DecodeString(encoded)
		user, password, paired := strings.Cut(string(credential), ":")
		if !basic || err != nil || !paired || password != s.password {
			t.Fatal("a CONNECT did not carry the release's proxy password")
		}
		users = append(users, user)
	}
	return sessions, users
}

func TestGitHubSessionNamesThePredicatesSessionToTheBrokerAndTheProxy(t *testing.T) {
	if d := agentsession.Detect(func(string) (string, bool) { return "", false }, agentsession.ProcessAncestry); d.Harness != "" {
		t.Skipf("this test runs under %s (pid %d), so no child of it is outside every harness", d.Harness, d.HarnessPID)
	}
	inherited := []string{"OMP_SESSION_ID=" + sessionA, "DISPATCH_SESSION_ID=" + sessionB, "OMPCODE=1"}
	for _, c := range []struct {
		name          string
		underOmp      bool
		env           []string
		socketSession string
		want          string
	}{
		{name: "under a harness with a session", underOmp: true, env: inherited, want: sessionA},
		{name: "under a harness with no session variable", underOmp: true, env: []string{"OMPCODE=1"}},
		{name: "outside every harness with session variables", env: inherited},
		{name: "with a socket that names the session", underOmp: true, env: inherited, socketSession: sessionC, want: sessionC},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := c.env
			if c.socketSession != "" {
				socket := agentsockettest.New(t)
				socket.Script(http.MethodGet, "/session", agentsockettest.Session(c.socketSession, ""))
				env = append(slices.Clone(env), "ENVOY_AGENT_SOCKET="+socket.Path)
			}
			sessions, users := readThroughGitHubSession(t, newGitHubSessionStandIn(t), c.underOmp, env...)
			wantSession := "null"
			if c.want != "" {
				wantSession = `"` + c.want + `"`
			}
			if !slices.Equal(sessions, []string{wantSession}) {
				t.Errorf("the broker took requests whose session_id was %q, want one with %s", sessions, wantSession)
			}
			if len(users) != 1 {
				t.Fatalf("the proxy took %d CONNECTs, want one", len(users))
			}
			requireAirlockCaller(t, users[0], c.want)
		})
	}
}

func TestGitHubSessionRefusesASocketThatNamesNoSessionBeforeAnyBrokerCall(t *testing.T) {
	t.Parallel()
	s := newGitHubSessionStandIn(t)
	refusing := agentsockettest.New(t)
	refusing.Script(http.MethodGet, "/session", agentsockettest.FirstBindingStarts()[0])
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSessionUnderOhMyPi(t, s.broker.URL, newKeyDir(t), dir, "PILOT_READ",
		"ENVOY_AGENT_SOCKET="+refusing.Path, "OMP_SESSION_ID="+sessionA, "DISPATCH_SESSION_ID="+sessionB)
	defer stop.Close()
	assertGitHubSessionRefused(t, cmd, ready, 1)
	text := diagnostics.String()
	assertOneGitHubSessionDiagnostic(t, text)
	if !strings.HasPrefix(text, "agent-secrets github-session: ") || !strings.Contains(text, refusing.Path) ||
		!strings.Contains(text, "no_session") || !strings.HasSuffix(text, "; nothing was sent\n") {
		t.Errorf("the relay wrote %q; want the refusal naming the socket, its no_session answer and that nothing was sent", text)
	}
	if calls, _, auths := s.take(); len(calls) != 0 || len(auths) != 0 {
		t.Errorf("a socket that names no session let the relay call the broker %q and the proxy %d times; want neither", calls, len(auths))
	}
	if got := refusing.Requests(); len(got) != 1 || got[0].Method != http.MethodGet || got[0].Path != "/session" {
		t.Errorf("socket requests %+v, want one GET /session", got)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Errorf("the refused relay left %d runtime entries: %v", len(files), err)
	}
	naming := agentsockettest.New(t)
	naming.Script(http.MethodGet, "/session", agentsockettest.Session(sessionC, ""))
	sessions, _ := readThroughGitHubSession(t, s, true, "ENVOY_AGENT_SOCKET="+naming.Path, "OMP_SESSION_ID="+sessionA, "DISPATCH_SESSION_ID="+sessionB)
	if !slices.Equal(sessions, []string{`"` + sessionC + `"`}) {
		t.Fatalf("the control with a socket that names session C: the broker took session_id %q, want C", sessions)
	}
}
