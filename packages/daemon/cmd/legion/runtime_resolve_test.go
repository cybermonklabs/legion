package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

func TestRuntimeResolveUsesOnlyTheRuntimeCredential(t *testing.T) {
	t.Parallel()
	const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	const runtimeToken = "runtime-credential-under-test"
	const daemonToken = "daemon-credential-under-test"
	const brief = "A brief seen only by the runtime."
	const instructions = "Deployment instructions only from the operator's file."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v2/runtime-handles/"+key || r.Header.Get("DPoP") == "" {
			t.Error("resolve did not make a proof-bound runtime handle read")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Header.Get("Authorization") {
		case "DPoP " + runtimeToken:
			fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"DEMO-1","role":"implementer","state":"open","brief":%q,"checkout":null}`, key, brief)
		case "DPoP " + daemonToken:
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Error("resolve presented an unexpected credential")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(server.Close)
	for _, row := range []struct {
		name, token string
		status      int
	}{
		{"daemon refused", daemonToken, 1},
		{"runtime accepted", runtimeToken, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeRuntimeResolveCredential(t, dir, row.token)
			if err := os.WriteFile(filepath.Join(dir, "instructions.md"), []byte(instructions+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`project: DEMO
state_dir: %s
postgres_dsn: postgres://legion@127.0.0.1:1/legion
dispatch_url: %s
dispatch_token_file: ./unused-pane-token
dispatch_token_broker: true
instructions: ./instructions.md
dispatch:
  runtime_token_file: ./runtime-credential
nats_urls: [nats://127.0.0.1:4222]
projects:
  DEMO: {}
github_apps:
  implement: {app_id: "1", token_command: "exit 1"}
  review: {app_id: "2", token_command: "exit 1"}
`, dir, server.URL)
			path := filepath.Join(dir, "legion.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{"legion", "runtime", "resolve", "--config", path, "--handle", key}, &stdout, &stderr); code != row.status {
				t.Fatalf("resolve exited %d: %s", code, stderr.String())
			}
			if strings.Contains(stdout.String()+stderr.String(), row.token) {
				t.Fatal("resolve emitted its credential")
			}
			if row.status != 0 {
				if stdout.Len() != 0 || !strings.Contains(stderr.String(), "Dispatch returned HTTP 403") {
					t.Fatal("the refusal must come from Dispatch without exposing work")
				}
				return
			}
			for _, want := range []string{brief, "Role: implementer", "Model: Oh My Pi configuration default (resolved at launch)\n", "Checkout: null", "# Deployment instructions (DEMO)", instructions} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("resolution did not show %q", want)
				}
			}
		})
	}
}

func writeRuntimeResolveCredential(t *testing.T, dir, token string) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := json.Marshal(map[string]string{"access_token": token, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runtime-credential"), credential, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeResolveRejectsUnservedRepositoryBeforeReviewMint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repo, stateProject, live, refusal string
	}{
		{"same owner but different repository", "example/other", "DEMO", `[{"repo":"example/widgets","apps":{"implement":true,"review":true}}]`, "does not serve overlay repository example/other"},
		{"different owner", "outside/widgets", "DEMO", `[{"repo":"example/widgets","apps":{"implement":true,"review":true}}]`, "does not serve overlay repository outside/widgets"},
		{"old repository name is not the served name", "example/old", "DEMO", `[{"repo":"example/old","servedAs":"example/widgets","apps":{"implement":true,"review":true}}]`, "does not serve overlay repository example/old"},
		{"repository without both apps", "example/widgets", "DEMO", `[{"repo":"example/widgets","apps":{"implement":false,"review":true}}]`, "does not serve overlay repository example/widgets"},
		{"repository evidence is unknown", "example/widgets", "DEMO", `[{"repo":"example/widgets"}]`, "does not serve overlay repository example/widgets"},
		{"wrong daemon project", "example/widgets", "OTHER", `[{"repo":"example/widgets","apps":{"implement":true,"review":true}}]`, "daemon serves project OTHER, not DEMO"},
		{"daemon state refused", "example/widgets", "", "", "check the project's served repositories"},
	} {
		t.Run(row.name, func(t *testing.T) {
			runtimeResolveRepository(t, row.repo, row.stateProject, row.live, row.refusal, false)
		})
	}
}

func TestRuntimeResolveRequestsAReviewReadLeaseForTheServedRepository(t *testing.T) {
	t.Parallel()
	runtimeResolveRepository(t, "Example/Widgets", "DEMO", `[{"repo":"example/old","servedAs":"example/widgets","apps":{"implement":true,"review":true}}]`,
		"get the GitHub Review App read lease", true)
}

func runtimeResolveRepository(t *testing.T, repo, stateProject, live, refusal string, reachesMint bool) {
	t.Helper()
	const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	const runtimeToken = "runtime-only-fixture-credential"
	const operatorToken = "operator-only-fixture-credential"
	var stateRead atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/runtime-handles/" + key:
			if r.Method != "GET" || r.Header.Get("Authorization") != "DPoP "+runtimeToken || r.Header.Get("DPoP") == "" {
				t.Error("Dispatch must receive only the proof-bound runtime credential")
				http.Error(w, "wrong credential", http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"DEMO-1","role":"implementer","state":"open","checkout":{"repo":%q,"ref":"work","base":"issue"}}`, key, repo)
		case "/legion/v1/state":
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+operatorToken || r.Header.Get("DPoP") != "" {
				t.Error("daemon state must receive only the operator credential")
				http.Error(w, "wrong credential", http.StatusForbidden)
				return
			}
			stateRead.Store(true)
			if stateProject == "" {
				http.Error(w, "state unavailable", http.StatusForbidden)
				return
			}
			fmt.Fprintf(w, `{"daemon":{"project":%q},"repositories":{"live":%s}}`, stateProject, live)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	writeRuntimeResolveCredential(t, dir, runtimeToken)
	if err := os.WriteFile(filepath.Join(dir, "operator-token"), []byte(operatorToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "review-lease-request")
	tokenCommand := `printf '%s|%s' "$LEGION_GITHUB_OWNER" "$LEGION_GITHUB_READ_ONLY" >` + shellprefix.Literal(record) + `; exit 42`
	body := fmt.Sprintf(`project: DEMO
state_dir: %s
port: %d
operator_token_file: ./operator-token
postgres_dsn: postgres://legion@127.0.0.1:1/legion
dispatch_url: %s
dispatch_token_file: ./unused-pane-token
dispatch_token_broker: true
dispatch:
  runtime_token_file: ./runtime-credential
nats_urls: [nats://127.0.0.1:4222]
projects:
  DEMO: {}
github_apps:
  implement: {app_id: "1", token_command: "exit 1"}
  review: {app_id: "2", token_command: %q}
`, dir, server.Listener.Addr().(*net.TCPAddr).Port, server.URL, tokenCommand)
	path := filepath.Join(dir, "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"legion", "runtime", "resolve", "--config", path, "--handle", key}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), refusal) {
		t.Errorf("resolve exit %d stdout %q stderr %q, want refusal containing %q", code, &stdout, &stderr, refusal)
	}
	if !stateRead.Load() {
		t.Error("resolve did not request authorized repository state")
	}
	mintedFor, err := os.ReadFile(record)
	if reachesMint {
		if err != nil || string(mintedFor) != "Example|1" {
			t.Errorf("review lease request = %q, %v, want a read lease for the served owner", mintedFor, err)
		}
	} else if !os.IsNotExist(err) {
		t.Errorf("an unserved repository reached Review App mint: %q, %v", mintedFor, err)
	}
	if strings.Contains(stdout.String()+stderr.String(), runtimeToken) || strings.Contains(stdout.String()+stderr.String(), operatorToken) {
		t.Error("resolve emitted a credential")
	}
}
