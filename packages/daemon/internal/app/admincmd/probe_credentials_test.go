package admincmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

//nolint:paralleltest // The command reads the process environment and uses http.DefaultTransport.
func TestProbeCredentialsCommand(t *testing.T) {
	const (
		brokerToken  = "test-probe-broker-credential"
		podToken     = "test-probe-pod-credential"
		bearerToken  = "test-probe-shared-credential"
		service      = "services.example.test"
		trade        = "POST /v1/oauth/token"
		whoami       = "GET /api/v1/whoami"
		project      = "GET /api/v1/projects/EXAMPLE/legion/daemon"
		listener     = "GET /v1/roles/legion-example-controller"
		dispatchLine = "probe-credentials: Dispatch credential=broker session=\"legion-daemon:EXAMPLE\"\n"
		listenerLine = "probe-credentials: Envoy listener credential=broker session=\"controller-session\"\n"
	)
	for _, tc := range []struct {
		name, refusal, service, diagnostic, output string
		status                                     int
		requests                                   []string
	}{
		{name: "broker", output: dispatchLine + listenerLine, requests: []string{trade, whoami, project, listener}},
		{name: "shared listener bearer", service: "Envoy listener", diagnostic: "envoy_token_file"},
		{name: "shared Dispatch bearer", service: "Dispatch", diagnostic: "dispatch_token_broker"},
		{name: "Dispatch refuses whoami", refusal: whoami, status: 401, service: "Dispatch", diagnostic: "HTTP 401", requests: []string{trade, whoami}},
		{name: "Dispatch refuses the project read", refusal: project, status: 403, service: "Dispatch", diagnostic: "HTTP 403", requests: []string{trade, whoami, project}},
		{name: "listener refuses", refusal: listener, status: 403, service: "Envoy listener", diagnostic: "status 403", requests: []string{trade, whoami, project, listener}},
		{name: "broker refuses", refusal: trade, status: 400, service: "Secrets broker", diagnostic: "invalid_grant", requests: []string{trade}},
		{name: "missing local identity", service: "Local identity", diagnostic: "AGENT_SECRETS_MACHINE_IDENTITY"},
		{name: "listener fault after authentication", refusal: listener, status: 500, diagnostic: "status 500", output: dispatchLine + "probe-credentials: Envoy listener credential=broker session=\"\"\n", requests: []string{trade, whoami, project, listener}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.Method + " " + r.URL.Path
				mu.Lock()
				requests = append(requests, key)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if key != trade {
					if r.Header.Get("Authorization") != "DPoP "+brokerToken || r.Header.Get("DPoP") == "" {
						t.Errorf("%s did not present the broker token with a proof", key)
					}
					if r.Header.Get("Legion-Daemon-Contract") != "" {
						t.Errorf("%s declared the daemon contract", key)
					}
				}
				if key == tc.refusal {
					w.WriteHeader(tc.status)
					switch key {
					case trade:
						_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
					case whoami:
						_, _ = io.WriteString(w, `{"error":"unauthorized","code":"UNAUTHORIZED"}`)
					case project:
						_, _ = io.WriteString(w, `{"error":"forbidden","code":"FORBIDDEN"}`)
					default:
						_, _ = io.WriteString(w, `{"error":"role lookup failed"}`)
					}
					return
				}
				switch key {
				case trade:
					fmt.Fprintf(w, `{"access_token":%q,"token_type":"DPoP","expires_in":3600,"issued_token_type":"urn:ietf:params:oauth:token-type:access_token"}`, brokerToken)
				case whoami:
					_, _ = io.WriteString(w, `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":"legion-daemon:EXAMPLE"}`)
				case project:
					_, _ = io.WriteString(w, `null`)
				case listener:
					_, _ = io.WriteString(w, `{"holder":"controller-session","holder_state":"live"}`)
				default:
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			t.Cleanup(server.Close)
			transport := defaultTransport.Clone()
			transport.Proxy = nil
			transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != service+":80" {
					return nil, fmt.Errorf("unexpected address %s", address)
				}
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}
			prior := http.DefaultTransport
			http.DefaultTransport = transport
			t.Cleanup(func() { http.DefaultTransport = prior; transport.CloseIdleConnections() })

			dir := t.TempDir()
			put := func(name, text string) string {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			t.Setenv("AGENT_SECRETS_URL", server.URL)
			t.Setenv("AGENT_SECRETS_MACHINE_TOKEN_FILE", put("pod-token", podToken))
			identity := "kubernetes"
			if tc.name == "missing local identity" {
				identity = ""
			}
			t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", identity)
			config := `project: EXAMPLE
postgres_dsn: postgres://legion@127.0.0.1:1/legion
state_dir: ./state
bind: 192.0.2.10
daemon_url: http://192.0.2.10:13370
envoy_url: http://services.example.test
operator_token_file: ./operator-token
dispatch_url: http://services.example.test
nats_urls: [nats://nats.example.test:4222]
projects:
  EXAMPLE: {}
github_apps:
  implement: {app_id: "1", private_key_command: "exit 1"}
  review: {app_id: "2", private_key_command: "exit 1"}
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    storage_class: test
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    agent_secrets:
      url: https://secrets.example.test
      token_file: /var/run/legion/exchange-token
      exchange_audience: legion-broker-exchange
`
			if tc.name == "shared Dispatch bearer" {
				put("dispatch-token", bearerToken)
				config += "dispatch_token_file: ./dispatch-token\n"
			} else {
				config += "dispatch_token_broker: true\n"
			}
			if tc.name == "shared listener bearer" {
				put("envoy-token", bearerToken)
				config += "envoy_token_file: ./envoy-token\n"
			}

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, []string{"legion", "probe-credentials", "--config", put("legion.yaml", config)}, &stdout, &stderr)
			wantCode := 0
			if tc.service != "" {
				wantCode = 1
				const prefix = "legion probe-credentials: "
				var service string
				for line := range strings.Lines(stderr.String()) {
					if text, ok := strings.CutPrefix(line, prefix); ok {
						service, _, _ = strings.Cut(text, ":")
					}
				}
				if service != tc.service {
					t.Errorf("refusing service = %q, want %q", service, tc.service)
				}
			}
			for _, token := range []string{brokerToken, podToken, bearerToken} {
				if strings.Contains(stdout.String(), token) || strings.Contains(stderr.String(), token) {
					t.Fatal("the command printed a token value")
				}
			}
			if code != wantCode || stdout.String() != tc.output || !strings.Contains(stderr.String(), tc.diagnostic) || ctx.Err() != nil {
				t.Errorf("exit %d, stdout %q, stderr %q, context %v; want exit %d, stdout %q and diagnostic %q before the deadline", code, stdout.String(), stderr.String(), ctx.Err(), wantCode, tc.output, tc.diagnostic)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(requests, tc.requests) {
				t.Errorf("requests = %v, want %v", requests, tc.requests)
			}
		})
	}
}
