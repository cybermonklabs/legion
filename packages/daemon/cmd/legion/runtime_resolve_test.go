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
	const brief = "A brief seen only by the runtime."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/v2/runtime-handles/"+key || r.Header.Get("DPoP") == "" {
			t.Error("resolve did not make a proof-bound runtime handle read")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Header.Get("Authorization") {
		case "DPoP " + runtimeToken:
			fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"DEMO-1","role":"implementer","state":"open","brief":%q,"checkout":{"repo":"example/widgets","ref":"main","base":null}}`, key, brief)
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
			for _, want := range []string{brief, "Role: implementer", "Model:", "example/widgets"} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("resolution did not show %q", want)
				}
			}
		})
	}
}
