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

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

//nolint:paralleltest // The command reads the process environment and uses http.DefaultTransport.
func TestProbeCredentialsCommand(t *testing.T) {
	const (
		brokerToken      = "test-probe-broker-credential"
		replacementToken = "test-probe-replacement-credential"
		podToken         = "test-probe-pod-credential"
		bearerToken      = "test-probe-shared-credential"
		service          = "services.example.test"
		trade            = "POST /v1/oauth/token"
		whoami           = "GET /api/v1/whoami"
		project          = "GET /api/v1/projects/EXAMPLE/legion/daemon"
		listener         = "GET /v1/roles/legion-example-controller"
		dispatchSession  = "legion-daemon:EXAMPLE"
		listenerSession  = "controller-session"
		inactive         = `{"error":"unauthorized","code":"BROKER_TOKEN_NOT_ACTIVE"}`
		invalidGrant     = `{"error":"invalid_grant"}`
		// echoed marks where a refusal's body quotes the credential its request presented.
		echoed = "{credential}"
	)
	type refusal struct {
		status int
		body   string
	}
	for _, tc := range []struct {
		name, service, diagnostic                                     string
		dispatchBearer, listenerBearer, noIdentity, absentToken, echo bool
		refusals                                                      map[int]refusal
		requests                                                      []string
	}{
		{name: "broker", requests: []string{trade, whoami, project, listener}},
		{name: "shared listener bearer", service: "Envoy listener", diagnostic: "envoy_token_file", listenerBearer: true},
		{name: "shared Dispatch bearer", service: "Dispatch", diagnostic: "dispatch_token_broker", dispatchBearer: true},
		{name: "Dispatch refuses whoami", service: "Dispatch", diagnostic: "HTTP 401", refusals: map[int]refusal{2: {401, `{"error":"unauthorized","code":"UNAUTHORIZED"}`}}, requests: []string{trade, whoami}},
		{name: "Dispatch refuses the project read", service: "Dispatch", diagnostic: "HTTP 403", refusals: map[int]refusal{3: {403, `{"error":"forbidden","code":"FORBIDDEN"}`}}, requests: []string{trade, whoami, project}},
		{name: "Dispatch accepts a new token", refusals: map[int]refusal{2: {401, inactive}}, requests: []string{trade, whoami, trade, whoami, project, listener}},
		{name: "Dispatch still refuses the new token", service: "Dispatch", diagnostic: "BROKER_TOKEN_NOT_ACTIVE", refusals: map[int]refusal{3: {401, inactive}, 5: {401, inactive}}, requests: []string{trade, whoami, project, trade, project}},
		{name: "broker refuses the second trade", service: "Secrets broker", diagnostic: "invalid_grant", refusals: map[int]refusal{2: {401, inactive}, 3: {400, invalidGrant}}, requests: []string{trade, whoami, trade}},
		{name: "listener refuses", service: "Envoy listener", diagnostic: "status 403", refusals: map[int]refusal{4: {403, `{"error":"role lookup failed"}`}}, requests: []string{trade, whoami, project, listener}},
		{name: "broker refuses", service: "Secrets broker", diagnostic: "invalid_grant", refusals: map[int]refusal{1: {400, invalidGrant}}, requests: []string{trade}},
		{name: "missing local identity", service: "Local identity", diagnostic: "AGENT_SECRETS_MACHINE_IDENTITY", noIdentity: true},
		{name: "unreadable pod token file", service: "Local identity", diagnostic: "AGENT_SECRETS_MACHINE_TOKEN_FILE", absentToken: true},
		{name: "listener lookup fault", service: "Envoy listener", diagnostic: "status 500", refusals: map[int]refusal{4: {500, `{"error":"role lookup failed"}`}}, requests: []string{trade, whoami, project, listener}},
		{name: "broker echoes the pod token", service: "Secrets broker", diagnostic: "invalid_grant", echo: true, refusals: map[int]refusal{1: {400, `{"error":"invalid_grant","error_description":"refused credential ` + echoed + `"}`}}, requests: []string{trade}},
		{name: "Dispatch echoes the broker token", service: "Dispatch", diagnostic: "FORBIDDEN", echo: true, refusals: map[int]refusal{2: {403, `{"error":"refused credential ` + echoed + `","code":"FORBIDDEN"}`}}, requests: []string{trade, whoami}},
		{name: "listener echoes the broker token", service: "Envoy listener", diagnostic: "status 403", echo: true, refusals: map[int]refusal{4: {403, `{"error":"refused credential ` + echoed + `"}`}}, requests: []string{trade, whoami, project, listener}},
		{name: "Dispatch echoes the token it asks to replace", diagnostic: "BROKER_TOKEN_NOT_ACTIVE", echo: true, refusals: map[int]refusal{2: {401, `{"error":"refused credential ` + echoed + `","code":"BROKER_TOKEN_NOT_ACTIVE"}`}}, requests: []string{trade, whoami, trade, whoami, project, listener}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests, echoes []string
			token := brokerToken
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.Method + " " + r.URL.Path
				mu.Lock()
				requests = append(requests, key)
				refused, found := tc.refusals[len(requests)]
				if key == trade && len(requests) > 1 {
					token = replacementToken
				}
				presented := token
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if key != trade {
					if r.Header.Get("Authorization") != "DPoP "+presented || r.Header.Get("DPoP") == "" {
						t.Errorf("%s did not present the broker token with a proof", key)
					}
					if _, declared := r.Header[http.CanonicalHeaderKey(dispatch.DaemonContractHeader)]; declared {
						t.Errorf("%s declared the daemon contract", key)
					}
				}
				if found {
					if tc.echo {
						credential := strings.TrimPrefix(r.Header.Get("Authorization"), "DPoP ")
						if key == trade {
							credential = r.PostFormValue("subject_token")
						}
						mu.Lock()
						echoes = append(echoes, credential)
						mu.Unlock()
						refused.body = strings.ReplaceAll(refused.body, echoed, credential)
					}
					w.WriteHeader(refused.status)
					_, _ = io.WriteString(w, refused.body)
					return
				}
				switch key {
				case trade:
					fmt.Fprintf(w, `{"access_token":%q,"token_type":"DPoP","expires_in":3600,"issued_token_type":"urn:ietf:params:oauth:token-type:access_token"}`, presented)
				case whoami:
					fmt.Fprintf(w, `{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":%q}`, dispatchSession)
				case project:
					_, _ = io.WriteString(w, `null`)
				case listener:
					fmt.Fprintf(w, `{"holder":%q,"holder_state":"live"}`, listenerSession)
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
			t.Setenv("AGENT_SECRETS_KEY_DIR", "")
			tokenFile := filepath.Join(dir, "pod-token")
			if !tc.absentToken {
				tokenFile = put("pod-token", podToken)
			}
			t.Setenv("AGENT_SECRETS_MACHINE_TOKEN_FILE", tokenFile)
			identity := "kubernetes"
			if tc.noIdentity {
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
			if tc.dispatchBearer {
				put("dispatch-token", bearerToken)
				config += "dispatch_token_file: ./dispatch-token\n"
			} else {
				config += "dispatch_token_broker: true\n"
			}
			if tc.listenerBearer {
				put("envoy-token", bearerToken)
				config += "envoy_token_file: ./envoy-token\n"
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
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
			mu.Lock()
			echoedCredentials := slices.Clone(echoes)
			mu.Unlock()
			if tc.echo && (len(echoedCredentials) == 0 || slices.Contains(echoedCredentials, "")) {
				t.Fatalf("echoed credentials %q, want the credential of each refused request", echoedCredentials)
			}
			for _, credential := range echoedCredentials {
				if strings.Contains(stdout.String(), credential) || strings.Contains(stderr.String(), credential) {
					t.Fatal("the command printed the credential a refusal echoed")
				}
			}
			for _, token := range []string{brokerToken, replacementToken, podToken, bearerToken} {
				if strings.Contains(stdout.String(), token) || strings.Contains(stderr.String(), token) {
					t.Fatal("the command printed a token value")
				}
			}
			if code != wantCode || !strings.Contains(stderr.String(), tc.diagnostic) || ctx.Err() != nil {
				t.Errorf("exit %d, stderr %q, context %v; want exit %d and diagnostic %q before the deadline", code, stderr.String(), ctx.Err(), wantCode, tc.diagnostic)
			}
			if wantCode == 0 {
				lines := slices.Collect(strings.Lines(stdout.String()))
				if len(lines) != 2 {
					t.Errorf("stdout = %q, want two credential result lines", stdout.String())
				}
				for _, want := range []struct{ service, session string }{
					{"Dispatch", dispatchSession},
					{"Envoy listener", listenerSession},
				} {
					if !slices.ContainsFunc(lines, func(line string) bool {
						fields := strings.Fields(line)
						return strings.Contains(line, want.service) && slices.Contains(fields, "credential=broker") &&
							slices.ContainsFunc(fields, func(field string) bool {
								return strings.Trim(strings.TrimPrefix(field, "session="), `"`) == want.session
							})
					}) {
						t.Errorf("stdout = %q, want %s's broker credential and returned session %q", stdout.String(), want.service, want.session)
					}
				}
			} else if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want no credential results on refusal", stdout.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(requests, tc.requests) {
				t.Errorf("requests = %v, want %v", requests, tc.requests)
			}
		})
	}
}
