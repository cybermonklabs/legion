//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testtmp"
)

const githubSessionFixtureSession = "receiver-test-session"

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

func TestGitHubSessionRoleDoesNotUseHostHelper(t *testing.T) {
	dir := githubSessionTestDir(t)
	path := filepath.Join(dir, "helper.sock")
	helper, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Close() })
	called := make(chan bool, 1)
	go func() {
		conn, err := helper.Accept()
		if err == nil {
			_ = conn.Close()
		}
		called <- err == nil
	}()
	broker := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(broker.Close)
	cmd, ready, stop, diagnostic := startGitHubSessionCommand(t, broker.URL, "", githubSessionTestDir(t), "GITHUB_SESSION", "",
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + path})
	defer stop.Close()
	assertGitHubSessionRefused(t, cmd, ready, 1)
	_ = helper.Close()
	if <-called || !strings.Contains(diagnostic.String(), "AGENT_SECRETS_KEY_DIR") {
		t.Fatalf("role session did not refuse its missing launch key before reaching the host helper: %s", diagnostic)
	}
}

func TestGitHubSessionSignalsUnconfiguredRoleWithoutOpeningSocket(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/requests" {
			t.Errorf("unexpected broker call: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"code":"GITHUB_SESSION_PROFILE_ABSENT","error":"this role has no GitHub session profile"}`)
	}))
	t.Cleanup(broker.Close)
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diag := startGitHubSessionCommand(t, broker.URL, newKeyDir(t), dir, "GITHUB_SESSION", "", nil)
	defer stop.Close()
	marker, err := io.ReadAll(ready)
	if err != nil || string(marker) != "unconfigured\n" {
		t.Errorf("readiness result = %q, %v; want unconfigured", marker, err)
	}
	if err := cmd.Wait(); err == nil {
		t.Errorf("CLI succeeded without an authorized GitHub profile: %s", diag)
	}
	if _, err := os.Lstat(filepath.Join(dir, githubSessionSocket)); !os.IsNotExist(err) {
		t.Fatalf("unconfigured role left a GitHub socket: %v", err)
	}
}

func TestGitHubSessionUploadUsesBoundAppNotStoragePath(t *testing.T) {
	const path = "/repos/acme/widgets/releases/7/assets?name=fixture.txt"
	proxyCalls := 0
	api := githubSessionTestRoundTrip(func(r *http.Request) (*http.Response, error) {
		proxyCalls++
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "fixture contents" || r.URL.Scheme != "https" ||
			r.URL.Host != "uploads.github.com" || r.URL.RequestURI() != path ||
			r.Header.Get("Authorization") != "Bearer fixture-placeholder" {
			t.Fatalf("upload did not preserve its URL/body or use the bound grant: %s %s %v", r.Method, r.URL, err)
		}
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody, Header: http.Header{}}, nil
	})
	for _, tc := range []struct {
		host, auth     string
		pilot, uploads bool
		status         int
	}{
		{"uploads.github.com", "token fixture-sentinel", false, true, http.StatusCreated},
		{"uploads.github.com", "token fixture-other", false, true, http.StatusForbidden},
		{"uploads.github.com", "token fixture-sentinel", false, false, http.StatusMethodNotAllowed},
		{"uploads.github.com", "token fixture-sentinel", true, false, http.StatusMethodNotAllowed},
		{"unapproved.example", "token fixture-sentinel", false, true, http.StatusMethodNotAllowed},
	} {
		h := newGitHubSessionRelay("fixture-sentinel", "fixture-placeholder", tc.pilot, tc.uploads, api, nil, nil, io.Discard)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("fixture contents"))
		req.Host = tc.host
		req.Header.Set("Authorization", tc.auth)
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("POST to %s, pilot=%t: got %d, want %d", tc.host, tc.pilot, rec.Code, tc.status)
		}
	}
	if proxyCalls != 1 {
		t.Fatalf("bound grant transport got %d calls, want exactly the authorized upload", proxyCalls)
	}
}

type githubSessionTestRoundTrip func(*http.Request) (*http.Response, error)

func (f githubSessionTestRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubSessionReleaseChecksSelectedProfile(t *testing.T) {
	const named = "APP_FOR_SESSION"
	const alias = "GITHUB_SESSION"
	const role = "AIRLOCK_GITHUB_LEGION_IMPLEMENTER"
	const target = "example-org/example-repo"
	const grantID = "11111111-1111-4111-8111-111111111111"
	const raw = "ghp_fixture_must_not_reach_the_socket"
	tlsFixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsFixture.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsFixture.Certificate().Raw}))
	for _, row := range []struct {
		test, requested, released, target, fault, decided string
		ready                                             bool
	}{
		{test: "named exact", requested: named, released: named, ready: true},
		{test: "named with uploads", requested: named, released: named, fault: "uploads", ready: true},
		{test: "named with an arbitrary second host", requested: named, released: named, fault: "extra host"},
		{test: "pilot exact", requested: named, released: named, target: target, ready: true},
		{test: "pilot cannot carry uploads", requested: named, released: named, target: target, fault: "uploads"},
		{test: "alias architect", requested: alias, released: "AIRLOCK_GITHUB_LEGION_ARCHITECT", ready: true},
		{test: "alias controller", requested: alias, released: "AIRLOCK_GITHUB_LEGION_CONTROLLER", ready: true},
		{test: "alias implementer", requested: alias, released: role, ready: true},
		{test: "alias merger", requested: alias, released: "AIRLOCK_GITHUB_LEGION_MERGER", ready: true},
		{test: "alias planner", requested: alias, released: "AIRLOCK_GITHUB_LEGION_PLANNER", ready: true},
		{test: "alias reviewer", requested: alias, released: "AIRLOCK_GITHUB_LEGION_REVIEWER", ready: true},
		{test: "alias tester", requested: alias, released: "AIRLOCK_GITHUB_LEGION_TESTER", ready: true},
		{test: "deployment named alias", requested: alias, released: "github.example.write", decided: "github.example.write", ready: true},
		{test: "alias changed after decision", requested: alias, released: role, decided: "github.example.write"},
		{test: "alias lacks a matching decision", requested: alias, released: role, fault: "missing decision"},
		{test: "alias returned instead of role", requested: alias, released: alias},
		{test: "arbitrary alias resolution", requested: alias, released: "ANOTHER_APP"},
		{test: "unlisted role", requested: alias, released: "AIRLOCK_GITHUB_LEGION_AUDITOR"},
		{test: "named grant returned a role", requested: named, released: role},
		{test: "targeted alias returned a role", requested: alias, released: role, target: target},
		{test: "wrong name", requested: named, released: "ANOTHER_APP"},
		{test: "raw value", requested: named, released: named, fault: "raw value"},
		{test: "extra name", requested: named, released: named, fault: "extra name"},
		{test: "unexpected target", requested: named, released: named, fault: "unexpected target"},
		{test: "raw proxy password", requested: named, released: named, fault: "raw proxy password"},
		{test: "raw installation token", requested: named, released: named, fault: "raw installation token"},
		{test: "alias raw value", requested: alias, released: role, fault: "raw value"},
		{test: "alias raw installation token", requested: alias, released: role, fault: "raw installation token"},
		{test: "alias extra name", requested: alias, released: role, fault: "extra name"},
	} {
		t.Run(row.test, func(t *testing.T) {
			token := testAirlockPlaceholder
			if row.fault == "raw installation token" {
				token = raw
			}
			entry := AirlockName{Value: `{"installations":{"example-org":{"token":"` + token + `"}}}`,
				Slots: map[string]string{"github:example-org": testAirlockPlaceholder}, Hosts: []string{"api.github.com"}}
			switch row.fault {
			case "uploads":
				entry.Hosts = append(entry.Hosts, "uploads.github.com")
			case "extra host":
				entry.Hosts = append(entry.Hosts, "unapproved.example")
			}
			values := GrantValues{Airlock: &AirlockRelease{ProxyURL: tlsFixture.URL, CACertificate: ca,
				ProxyPassword: testAirlockPlaceholder, Names: map[string]AirlockName{row.released: entry}}}
			var locations []string
			if row.target != "" {
				locations = []string{"https://github.com/" + row.target}
				entry.Value, entry.Slots = testAirlockPlaceholder, map[string]string{"value": testAirlockPlaceholder}
				values.Airlock.Names[row.released] = entry
				values.Locations = locations
			}
			switch row.fault {
			case "raw value":
				values.Values = map[string]string{row.released: raw}
			case "extra name":
				values.Airlock.Names["ANOTHER_APP"] = entry
			case "unexpected target":
				values.Locations = []string{"https://github.com/example-org/example-repo"}
			case "raw proxy password":
				values.Airlock.ProxyPassword = raw
			}
			var requests, releases atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /v1/requests":
					requests.Add(1)
					var body createRequestBody
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error("could not decode the grant request")
						http.Error(w, "bad request", http.StatusBadRequest)
						return
					}
					obj, err := record.VerifyRequestObject(body.Request, "http://"+r.Host, time.Minute, time.Now())
					if err != nil || len(obj.Details) != 1 || obj.Details[0].Identifier != row.requested || !slices.Equal(obj.Details[0].Locations, locations) {
						t.Error("grant request did not sign exactly the requested profile and scope")
						http.Error(w, "wrong request", http.StatusBadRequest)
						return
					}
					answer := map[string]any{"request_id": "session-request", "state": "granted", "grant_id": grantID}
					decision := row.decided
					if decision == "" && row.requested == alias && (row.ready || row.fault != "") && row.fault != "missing decision" {
						decision = row.released
					}
					if decision != "" {
						answer["secrets"] = []SecretDecision{{Name: decision, Decision: "automatic"}}
					}
					writeJSON(w, answer)
				case "POST /v1/grants/" + grantID + "/values":
					releases.Add(1)
					writeJSON(w, values)
				default:
					http.NotFound(w, r)
				}
			}))
			defer broker.Close()
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSessionCommand(t, broker.URL, newKeyDir(t), dir, row.requested, row.target, nil)
			defer stop.Close()
			if row.ready {
				if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
					_ = cmd.Wait()
					t.Fatalf("approved release did not start the socket: %q, %v: %s", line, err, diagnostics)
				}
				hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
				if err != nil || !strings.Contains(string(hosts), "oauth_token: github-session-") ||
					strings.Contains(string(hosts), testAirlockPlaceholder) || strings.Contains(string(hosts), raw) {
					t.Fatal("the GitHub CLI config did not hold only a local sentinel")
				}
				if err := stop.Close(); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Wait(); err != nil {
					t.Fatalf("close the socket's liveness pipe: %v: %s", err, diagnostics)
				}
			} else {
				assertGitHubSessionRefused(t, cmd, ready, 1)
			}
			if requests.Load() != 1 || releases.Load() != 1 {
				t.Fatalf("the socket made %d requests and %d releases; want one request and one release", requests.Load(), releases.Load())
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("unusable release left %d runtime entries: %v", len(files), err)
			}
			if strings.Contains(diagnostics.String(), raw) {
				t.Fatal("the raw credential reached the diagnostics")
			}
		})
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
	return startGitHubSessionCommandAt(t, broker, keyDir, fixture, dir, profile, "example-org/example-repo", extraEnv)
}

func startGitHubSessionWithTarget(t *testing.T, broker, keyDir, dir, profile, target string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionCommand(t, broker, keyDir, dir, profile, target, extraEnv)
}

func startGitHubSessionCommand(t *testing.T, broker, keyDir, dir, profile, target string, extraEnv []string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionCommandAt(t, broker, keyDir, dir, dir, profile, target, extraEnv)
}

func startGitHubSessionCommandAt(t *testing.T, broker, keyDir, fixture, dir, profile, target string, extraEnv []string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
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
	if target != "" {
		args = append(args, "--target", target)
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
	cmd.Env = append(cmd.Environ(), "HOME="+t.TempDir(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir, "OMP_SESSION_ID="+githubSessionFixtureSession)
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
