//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testtmp"
)

func TestGitHubSessionSignalsOnlyADialFailureForWrites(t *testing.T) {
	t.Parallel()
	const (
		path = "/repos/example-org/widgets/statuses/fixture-commit"
		body = `{"state":"success"}`
	)
	for _, row := range []struct {
		name       string
		dialFailed bool
		upstream   bool
		wantSignal string
		wantSent   int
	}{
		{name: "connection failed before send", dialFailed: true, wantSignal: "1"},
		{name: "write sent with no answer", wantSent: 1},
		{name: "upstream supplies an outage header", upstream: true, wantSent: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			sent := 0
			upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if row.dialFailed {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: io.ErrClosedPipe}
				}
				sent++
				defer req.Body.Close()
				content, err := io.ReadAll(req.Body)
				if err != nil || string(content) != body || req.Method != http.MethodPost || req.URL.Path != path {
					t.Errorf("forwarded request = %s %s %q (%v)", req.Method, req.URL.Path, content, err)
				}
				if !row.upstream {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"X-Legion-Cipher-Unreachable": {"1"}},
					Body:       http.NoBody,
					Request:    req,
				}, nil
			})
			relay := newGitHubSessionRelay("fixture-marker", "fixture-proxy", false, false, upstream, nil, nil, io.Discard, func() {})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			req.Host = "api.github.com"
			req.Header.Set("Authorization", "Bearer fixture-marker")
			response := httptest.NewRecorder()
			relay.ServeHTTP(response, req)
			if signal := response.Header().Get("X-Legion-Cipher-Unreachable"); signal != row.wantSignal ||
				response.Code != http.StatusBadGateway || sent != row.wantSent {
				t.Errorf("relay response = status %d, outage signal %q, writes %d; want 502, %q, %d", response.Code, signal, sent, row.wantSignal, row.wantSent)
			}
		})
	}
}

func TestGitHubSessionMarksOnlyBrokerRoutingRefusals(t *testing.T) {
	t.Parallel()
	const (
		noLookup = "X-Cipher-GitHub-No-Lookup"
		marker   = "X-Legion-GitHub-Owner-Route"
	)
	canonicalMarker := http.CanonicalHeaderKey(marker)
	for _, row := range []struct {
		name, code, forwarded, want string
		pilot                       bool
	}{
		{name: "repository id", code: "GITHUB_ACCOUNT_NEEDS_LOOKUP", forwarded: "false", want: "1"},
		{name: "unnamed", code: "GITHUB_ACCOUNT_UNNAMED", forwarded: "false", want: "1"},
		{name: "pilot refusal", code: "GITHUB_ACCOUNT_UNNAMED", forwarded: "false", pilot: true},
		{name: "forwarded response", code: "GITHUB_ACCOUNT_UNNAMED", forwarded: "true"},
		{name: "ambiguous response", code: "GITHUB_ACCOUNT_UNNAMED", forwarded: "unknown"},
		{name: "policy refusal", code: "NOT_ALLOWED", forwarded: "false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const refusal = "fixture refusal"
			upstream := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				wantHeader := "1"
				if row.pilot {
					wantHeader = ""
				}
				if got := req.Header.Get(noLookup); got != wantHeader {
					t.Errorf("request to the broker has no-lookup header %q; want %q", got, wantHeader)
				}
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header: http.Header{
						"Cipher-Proxy-Code":      {row.code},
						"Cipher-Proxy-Forwarded": {row.forwarded},
						canonicalMarker:          {"forged"},
					},
					Trailer: http.Header{canonicalMarker: {"forged"}},
					Body:    io.NopCloser(strings.NewReader(refusal)),
					Request: req,
				}, nil
			})
			relay := newGitHubSessionRelay("fixture-marker", "fixture-proxy", row.pilot, false, upstream, nil, nil, io.Discard, func() {})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/rate_limit", nil)
			req.Host = "api.github.com"
			req.Header.Set("Authorization", "Bearer fixture-marker")
			req.Header.Set(noLookup, "client value")
			response := httptest.NewRecorder()
			relay.ServeHTTP(response, req)
			got := response.Result()
			defer got.Body.Close()
			if signal := got.Header.Get(marker); got.StatusCode != http.StatusBadRequest || signal != row.want || got.Trailer.Get(marker) != "" || response.Body.String() != refusal || got.Header.Get("Cipher-Proxy-Code") != row.code {
				t.Errorf("status %d, owner-route marker %q, trailer %q, code %q, body %q; want 400, marker %q, no trailer, code %q and the broker's refusal",
					got.StatusCode, signal, got.Trailer.Get(marker), got.Header.Get("Cipher-Proxy-Code"), response.Body.String(), row.want, row.code)
			}
		})
	}
}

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

func TestGitHubSessionReportsLegacyOnlyForARoleWithoutAProfile(t *testing.T) {
	for _, row := range []struct {
		name, profile, code string
		status              int
		closed              bool
		want                string
		exit                int
	}{
		{name: "role without a GitHub session profile", profile: githubSessionAlias, status: http.StatusForbidden, code: "GITHUB_SESSION_PROFILE_ABSENT", want: "legacy\n"},
		{name: "role step required", profile: githubSessionAlias, status: http.StatusForbidden, code: "GITHUB_ROLE_STEP_REQUIRED", exit: 1},
		{name: "absent profile code on another status", profile: githubSessionAlias, status: http.StatusConflict, code: "GITHUB_SESSION_PROFILE_ABSENT", exit: 1},
		{name: "read-only pilot profile", profile: "PILOT_READ", status: http.StatusForbidden, code: "GITHUB_SESSION_PROFILE_ABSENT", exit: 1},
		{name: "broker not dialed", profile: githubSessionAlias, closed: true, want: "unreachable\n", exit: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var requests atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/requests" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(row.status)
				fmt.Fprintf(w, `{"code":%q,"error":"fixture refusal"}`, row.code)
			}))
			defer broker.Close()
			if row.closed {
				broker.Close()
			}
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSession(t, broker.URL, newKeyDir(t), dir, row.profile)
			defer stop.Close()
			line, err := io.ReadAll(ready)
			waitErr := cmd.Wait()
			if err != nil || string(line) != row.want || cmd.ProcessState.ExitCode() != row.exit {
				t.Fatalf("ready fd = %q (%v), exit %d (%v), want %q and exit %d: %s", line, err, cmd.ProcessState.ExitCode(), waitErr, row.want, row.exit, diagnostics)
			}
			wantRequests := int32(1)
			if row.closed {
				wantRequests = 0
			}
			if n := requests.Load(); n != wantRequests {
				t.Fatalf("made %d broker requests, want %d", n, wantRequests)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("left %d runtime entries: %v", len(files), err)
			}
			if row.exit == 0 {
				if diagnostics.Len() != 0 {
					t.Fatalf("legacy disposition wrote a diagnostic: %s", diagnostics)
				}
			} else {
				assertOneGitHubSessionDiagnostic(t, diagnostics.String())
			}
		})
	}
}

func TestGitHubSessionAncestorAcceptsOnlyANonWritableNamespaceRoot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path string
		mode       os.FileMode
		owner      int
		want       bool
	}{
		{name: "unmapped namespace root", path: "/", mode: 0755, owner: 65534, want: true},
		{name: "group-writable namespace root", path: "/", mode: 0775 | os.ModeSticky, owner: 65534},
		{name: "other-writable namespace root", path: "/", mode: 0757, owner: 65534},
		{name: "unmapped ordinary ancestor", path: "/work", mode: 0755, owner: 65534},
		{name: "read-only root owned by another user", path: "/", mode: 0555, owner: 1001, want: true},
		{name: "other-writable root", path: "/", mode: 0777 | os.ModeSticky},
		{name: "sticky temporary ancestor", path: "/tmp", mode: 0777 | os.ModeSticky, want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := githubSessionAncestorSafe(row.path, row.mode, row.owner, 1000); got != row.want {
				t.Errorf("ancestor %s with mode %s and owner %d accepted = %t, want %t", row.path, row.mode, row.owner, got, row.want)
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
	untrustedParent := func(path string, uid int) int {
		if path == parent {
			return os.Geteuid() + 1
		}
		if owner != nil {
			return owner(path, uid)
		}
		return uid
	}
	if root, err := openGitHubSessionDir(rejected, untrustedParent); err == nil {
		root.Close()
		t.Fatal("control: the production check accepted an untrusted ancestor owner")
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
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyWriter.Close()
	t.Cleanup(func() { _ = ready.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	args := []string{"--runtime-dir", dir, "--profile", profile, "--ready-fd", "3"}
	if profile != githubSessionAlias {
		args = append(args, "--target", "example-org/example-repo")
	}
	var cmd *exec.Cmd
	if githubSessionTestAncestorOwner(fixture) != nil {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd = exec.CommandContext(ctx, self, append([]string{githubSessionSandboxChild, fixture}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, buildAgentSecrets(t), append([]string{"github-session"}, args...)...)
	}
	cmd.Env = append(cmd.Environ(), "HOME="+t.TempDir(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir, "OMP_SESSION_ID=receiver-test-session")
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

func socketGitHubSessionClient(dir string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "github.sock"))
		},
	}}
}
