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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeResolveUsesOnlyTheRuntimeCredential(t *testing.T) {
	t.Parallel()
	const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	const runtimeToken = "runtime-credential-under-test"
	const daemonToken = "daemon-credential-under-test"
	const workerToken = "worker-credential-under-test"
	const foreignToken = "foreign-runtime-credential-under-test"
	const brief = "A brief seen only by the runtime."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle := r.URL.Path == "/api/v2/runtime-handles/"+key
		architect := r.URL.Path == "/api/v2/issues/DEMO-2/work-record"
		if r.Method != "GET" || (!handle && !architect) || r.Header.Get("DPoP") == "" {
			t.Error("resolve did not make a proof-bound runtime read")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Header.Get("Authorization") {
		case "DPoP " + runtimeToken:
			if handle {
				fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"DEMO-1","role":"implementer","state":"open","brief":%q,"checkout":{"repo":"example/widgets","ref":"main","base":null}}`, key, brief)
			} else {
				fmt.Fprint(w, `{"issue_key":"DEMO-2","mode":"a2","run_epoch":1,"mode_epoch":1,"record_revision":2,"architect_kind":"child",
					"obligations":[{"obligation_id":"owed-1","kind":"report","source_id":"report-1","state":"open"}],
					"sub_owner_of":[{"parent_issue":"DEMO-1","task_id":"component","request_id":"1494c83a-cac2-4353-b228-ca237830e649"}]}`)
			}
		case "DPoP " + daemonToken, "DPoP " + workerToken, "DPoP " + foreignToken:
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Error("resolve presented an unexpected credential")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(server.Close)
	for _, surface := range []struct {
		name string
		args []string
		want []string
	}{
		{"handle", []string{"--handle", key}, []string{brief, "Role: implementer", "Model:", "example/widgets"}},
		{"architect", []string{"--issue", "DEMO-2", "--architect"}, []string{"owed-1", "Role: architect", "component", "DEMO-1", "1494c83a-cac2-4353-b228-ca237830e649"}},
	} {
		for _, row := range []struct {
			name, token string
			status      int
		}{
			{"daemon refused", daemonToken, 1},
			{"worker refused", workerToken, 1},
			{"foreign runtime refused", foreignToken, 1},
			{"runtime accepted", runtimeToken, 0},
		} {
			t.Run(surface.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := x509.MarshalPKCS8PrivateKey(private)
				if err != nil {
					t.Fatal(err)
				}
				credential, err := json.Marshal(map[string]string{"access_token": row.token, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "runtime-credential"), credential, 0o600); err != nil {
					t.Fatal(err)
				}
				body := fmt.Sprintf(`project: DEMO
state_dir: %s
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
  review: {app_id: "2", token_command: "exit 1"}
`, dir, server.URL)
				path := filepath.Join(dir, "legion.yaml")
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				args := append([]string{"legion", "runtime", "resolve", "--config", path}, surface.args...)
				if code := run(t.Context(), args, &stdout, &stderr); code != row.status {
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
				for _, want := range surface.want {
					if !strings.Contains(stdout.String(), want) {
						t.Errorf("resolution did not show %q", want)
					}
				}
			})
		}
	}
}
