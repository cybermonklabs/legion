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
			cmd, ready, stop, diagnostics := startGitHubSession(t, broker.URL, keyDir, row.path, "PILOT_READ")
			defer stop.Close()
			assertGitHubSessionRefused(t, cmd, ready, 2)
			assertOneGitHubSessionDiagnostic(t, diagnostics.String())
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
		test, requested, released, target, fault string
		ready                                    bool
	}{
		{test: "named exact", requested: named, released: named, ready: true},
		{test: "pilot exact", requested: named, released: named, target: target, ready: true},
		{test: "alias architect", requested: alias, released: "AIRLOCK_GITHUB_LEGION_ARCHITECT", ready: true},
		{test: "alias controller", requested: alias, released: "AIRLOCK_GITHUB_LEGION_CONTROLLER", ready: true},
		{test: "alias implementer", requested: alias, released: role, ready: true},
		{test: "alias merger", requested: alias, released: "AIRLOCK_GITHUB_LEGION_MERGER", ready: true},
		{test: "alias planner", requested: alias, released: "AIRLOCK_GITHUB_LEGION_PLANNER", ready: true},
		{test: "alias reviewer", requested: alias, released: "AIRLOCK_GITHUB_LEGION_REVIEWER", ready: true},
		{test: "alias tester", requested: alias, released: "AIRLOCK_GITHUB_LEGION_TESTER", ready: true},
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
					writeJSON(w, map[string]any{"request_id": "session-request", "state": "granted", "grant_id": grantID})
				case "POST /v1/grants/" + grantID + "/values":
					releases.Add(1)
					writeJSON(w, values)
				default:
					http.NotFound(w, r)
				}
			}))
			defer broker.Close()
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSessionWithTarget(t, broker.URL, newKeyDir(t), dir, row.requested, row.target)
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
				t.Fatal("the socket did not request and release exactly one grant")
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
	root, err := openGitHubSessionDir(rejected)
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
	if root, err := openGitHubSessionDir(rejected); err == nil {
		root.Close()
		t.Fatal("control: the relay accepted a group-writable non-sticky ancestor")
	}

	selected := githubSessionTestDir(t)
	logGitHubSessionFixtureModes(t, "selected fixture", selected)
	root, err = openGitHubSessionDir(selected)
	if err != nil {
		t.Fatalf("the selected fixture cannot start a relay: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
}

func logGitHubSessionFixtureModes(t *testing.T, label, dir string) {
	t.Helper()
	for depth := 0; ; depth++ {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		uid, ok := fileOwner(info)
		if !ok {
			t.Fatal("the fixture path has no owner")
		}
		t.Logf("%s depth=%d mode=%s uid=%d euid=%d", label, depth, info.Mode(), uid, os.Geteuid())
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
		root, err := openGitHubSessionDir(dir)
		if err != nil {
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

func startGitHubSession(t *testing.T, broker, keyDir, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionWithTarget(t, broker, keyDir, dir, profile, "example-org/example-repo", extraEnv...)
}

func startGitHubSessionWithTarget(t *testing.T, broker, keyDir, dir, profile, target string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyWriter.Close()
	t.Cleanup(func() { _ = ready.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	args := []string{"github-session", "--runtime-dir", dir, "--profile", profile, "--ready-fd", "3"}
	if target != "" {
		args = append(args, "--target", target)
	}
	cmd := exec.CommandContext(ctx, buildAgentSecrets(t), args...)
	cmd.Env = append(cmd.Environ(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir, "OMP_SESSION_ID=receiver-test-session")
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
