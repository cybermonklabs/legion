package admincmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/answerreason"
	"github.com/sjawhar/envoy/listenerwire"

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
		// echoed marks where a refusal's body quotes the credential its request presented, and
		// encoded where it quotes it with each byte percent-encoded, each character \u-escaped and
		// in base64.
		echoed  = "{credential}"
		encoded = "{encoded credential}"
		// serviceWords are words a service chose that are no code or id the probe declares.
		serviceWords = "SERVICE-OWN-WORDS-5713"
		// soon marks a time three seconds after the answer that holds it, on the broker client's clock.
		soon   = "{soon}"
		lateBy = 2500 * time.Millisecond
		// codeShaped is a broker token with the form of a refusal's code, which Dispatch's API declares no code of.
		codeShaped = "PROBE_TEST_ACCESS_28472"
	)
	// whoamiNaming is a whoami answer whose member names the credential the request presented.
	whoamiNaming := func(member string) string {
		fields := map[string]string{"kind": "agent", "owner": "operator@example.test", "project": "EXAMPLE", "session": dispatchSession}
		fields[member] = echoed
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	// trailing is a whole 200 answer with body, then on the same connection the credential its
	// request presented.
	trailing := func(body string) string {
		return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s%s", len(body), body, echoed)
	}
	// chunked is an answer whose one chunk is body, then a trailer line that does not parse, which
	// holds words of the service's own and the credential its request presented.
	chunked := func(status, header, body string) string {
		return fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: application/json\r\n%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n%s %s %s\r\n\r\n", status, header, len(body), body, serviceWords, echoed, encoded)
	}
	type refusal struct {
		status int
		body   string
	}
	// roleRefusal, tokenAnswer, caller and roleHolder are the types each service's answer is read
	// into: the listener's 404 to a role lookup, the broker's token answer (RFC 6749 section 5.1),
	// Dispatch's whoami and the listener's role holder.
	roleRefusal := func() any { return &listenerwire.RoleRefusal{} }
	tokenAnswer := func() any {
		return &struct {
			AccessToken string `json:"access_token"`
		}{}
	}
	caller := func() any { return &dispatch.Caller{} }
	roleHolder := func() any { return &listenerwire.RoleHolder{} }
	retradeRefused := refusal{400, `{"error":"invalid_dpop_proof","error_description":"` + serviceWords + ` ` + echoed + ` ` + encoded + `"}`}
	type probeCase struct {
		name, service, diagnostic                                     string
		dispatchBearer, listenerBearer, noIdentity, absentToken, echo bool
		refusals                                                      map[int]refusal
		requests                                                      []string
		// issued is the broker's token when it is not brokerToken; dispatch and listener are the
		// services' printed sessions when they are not dispatchSession and listenerSession.
		issued, dispatch, listener string
		// raw answers request N with these bytes as written, with the credential that request
		// presented in place of echoed.
		raw map[int]string
		// decodedAs is the type the service reads the last refused body into, when the probe must
		// print what Go's JSON decoder says of that body: the kind of failure, and the byte it
		// stopped at or the type it wanted, and not the decoder's own message.
		decodedAs func() any
		// late is the request answered after the broker client's clock moves on by lateBy;
		// dialFails the connection to the services the probe cannot make, with an error in words
		// of the network's own.
		late, dialFails int
		// answeredAt is the request a malformed answer of the shared table answers: the probe may
		// recover from it by asking again, or refuse it as service, and its requests are not
		// listed.
		answeredAt int
	}
	cases := []probeCase{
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
		{name: "Dispatch echoes the broker token", service: "Dispatch", diagnostic: "ORIGIN_REFUSED", echo: true, refusals: map[int]refusal{2: {403, `{"error":"refused credential ` + echoed + `","code":"ORIGIN_REFUSED"}`}}, requests: []string{trade, whoami}},
		{name: "listener echoes the broker token", service: "Envoy listener", diagnostic: "status 403", echo: true, refusals: map[int]refusal{4: {403, `{"error":"refused credential ` + echoed + `"}`}}, requests: []string{trade, whoami, project, listener}},
		{name: "Dispatch echoes the token it asks to replace", diagnostic: "BROKER_TOKEN_NOT_ACTIVE", echo: true, refusals: map[int]refusal{2: {401, `{"error":"refused credential ` + echoed + `","code":"BROKER_TOKEN_NOT_ACTIVE"}`}}, requests: []string{trade, whoami, trade, whoami, project, listener}},
		{name: "Dispatch's code is the token, which is a code Dispatch declares", service: "Dispatch", diagnostic: "HTTP 403", echo: true, issued: "ORIGIN_REFUSED", refusals: map[int]refusal{2: {403, `{"error":"refused","code":"` + echoed + `"}`}}, requests: []string{trade, whoami}},
		{name: "Dispatch's code is the code-shaped token", service: "Dispatch", diagnostic: "HTTP 403", echo: true, issued: codeShaped, refusals: map[int]refusal{2: {403, `{"error":"refused","code":"` + echoed + `"}`}}, requests: []string{trade, whoami}},
		{name: "whoami names the token as the session", service: "Dispatch", diagnostic: dispatchSession, echo: true, refusals: map[int]refusal{2: {200, whoamiNaming("session")}}, requests: []string{trade, whoami}},
		{name: "whoami names the token as the project", service: "Dispatch", diagnostic: "EXAMPLE", echo: true, refusals: map[int]refusal{2: {200, whoamiNaming("project")}}, requests: []string{trade, whoami}},
		{name: "whoami names the token as the owner of an unreadable project", service: "Dispatch", diagnostic: "PROJECT_NOT_FOUND", echo: true, refusals: map[int]refusal{2: {200, whoamiNaming("owner")}, 3: {404, `{"error":"no such project","code":"PROJECT_NOT_FOUND"}`}}, requests: []string{trade, whoami, project}},
		{name: "listener names the token as the holder", echo: true, listener: "withheld", refusals: map[int]refusal{4: {200, `{"holder":"` + echoed + `","holder_state":"live"}`}}, requests: []string{trade, whoami, project, listener}},
		{name: "Dispatch redirects to a host the token names", echo: true, raw: map[int]string{2: "HTTP/1.1 302 Found\r\nLocation: http://" + echoed + ".example.test/api/v1/whoami\r\nContent-Length: 0\r\n\r\n"}, requests: []string{trade, whoami, whoami, project, listener}},
		{name: "the broker token is the Dispatch session whoami answers", issued: dispatchSession, dispatch: "withheld", requests: []string{trade, whoami, project, listener}},
		{name: "listener's 404 is not JSON", service: "Envoy listener", diagnostic: "status 404", echo: true, decodedAs: roleRefusal, refusals: map[int]refusal{4: {404, `{"error":"` + echoed}}, requests: []string{trade, whoami, project, listener}},
		{name: "listener's 404 is JSON of another shape", service: "Envoy listener", diagnostic: "status 404", decodedAs: roleRefusal, refusals: map[int]refusal{4: {404, `{"error":404}`}}, requests: []string{trade, whoami, project, listener}},
		{name: "Dispatch sends the token after its whole answer", echo: true, raw: map[int]string{2: trailing(`{"kind":"agent","owner":"operator@example.test","project":"EXAMPLE","scopes":[],"service":null,"session":"` + dispatchSession + `"}`)}, requests: []string{trade, whoami, project, listener}},
		{name: "the broker's token type is the token it issues", refusals: map[int]refusal{1: {200, `{"access_token":"` + brokerToken + `","token_type":"` + brokerToken + `","expires_in":3600}`}}, requests: []string{trade, trade, whoami, project, listener}},
		{name: "Dispatch's refusal with a proof nonce ends in a trailer line that does not parse", echo: true, raw: map[int]string{2: chunked("400 Bad Request", "DPoP-Nonce: nonce\r\n", `{"error":"refused"}`)}, requests: []string{trade, whoami, whoami, project, listener}},
		{name: "the connection to Dispatch fails in words of the network's own", dialFails: 1, requests: []string{trade, whoami, project, listener}},
		{name: "broker refuses a later trade in words of its own while its token is live", echo: true, late: 2, refusals: map[int]refusal{1: {200, `{"access_token":"` + brokerToken + `","token_type":"DPoP","expires_in":11,"credential_id":"` + serviceWords + `","credential_expires_at":"` + soon + `"}`}, 3: retradeRefused, 5: retradeRefused}, requests: []string{trade, whoami, trade, project, trade, listener}},
		// A broker refusal whose error or error_description holds a control character has no
		// printable form, so any wrapper that prints the broker's answer prints it in a form of
		// its own: none of it may reach the probe's refusal or its retry warning.
		{name: "broker refuses in an error_description that holds a newline", service: "Secrets broker", diagnostic: "invalid_grant", echo: true, refusals: map[int]refusal{1: {400, `{"error":"invalid_grant","error_description":"` + serviceWords + `\n` + echoed + ` ` + encoded + `"}`}}, requests: []string{trade}},
		{name: "broker refuses in an error_description that holds a tab", service: "Secrets broker", diagnostic: "invalid_grant", echo: true, refusals: map[int]refusal{1: {400, `{"error":"invalid_grant","error_description":"` + serviceWords + `\t` + echoed + ` ` + encoded + `"}`}}, requests: []string{trade}},
		{name: "broker refuses with an error that holds a newline", service: "Secrets broker", diagnostic: "HTTP 400", echo: true, refusals: map[int]refusal{1: {400, `{"error":"invalid_grant\n` + serviceWords + ` ` + echoed + ` ` + encoded + `"}`}}, requests: []string{trade}},
		{name: "broker refuses a trade for a while in words that hold a newline", diagnostic: "invalid_dpop_proof", echo: true, refusals: map[int]refusal{1: {400, `{"error":"invalid_dpop_proof","error_description":"` + serviceWords + `\n` + echoed + ` ` + encoded + `"}`}}, requests: []string{trade, trade, whoami, project, listener}},
		{name: "broker refuses the second trade in words that hold a newline", service: "Secrets broker", diagnostic: "invalid_grant", echo: true, refusals: map[int]refusal{2: {401, inactive}, 3: {400, `{"error":"invalid_grant","error_description":"` + serviceWords + `\n` + echoed + ` ` + encoded + `"}`}}, requests: []string{trade, whoami, trade}},
	}
	// requestReason is what the shared request reason says of a request that failed for a reason
	// of kind.
	requestReason := func(kind answerreason.Kind) string {
		reason, _ := answerreason.Request(&answerreason.Failure{Kind: kind})
		return reason
	}
	// Each malformed answer of this one table answers each service in turn: the broker's first
	// trade, Dispatch's whoami and the listener's role lookup. Each service's path must say it by
	// the same reason, and print none of its words.
	for _, service := range []struct {
		name, refusing string
		request        int
		decodedAs      func() any
	}{
		{"the broker's trade", "Secrets broker", 1, tokenAnswer},
		{"Dispatch's whoami", "Dispatch", 2, caller},
		{"the listener's role lookup", "Envoy listener", 4, roleHolder},
	} {
		unread := requestReason(answerreason.Unread)
		for _, malformed := range []struct {
			name, reason string
			answer       *refusal
			raw          string
		}{
			{name: "is not JSON", answer: &refusal{200, `{"access_token":"` + echoed + `","session":"` + echoed + `","holder":"` + echoed + `" ` + serviceWords + `}`}},
			{name: "is JSON of another shape", answer: &refusal{200, `{"access_token":["` + echoed + `"],"session":["` + echoed + `"],"holder":["` + echoed + `"]}`}},
			{name: "redirects to a Location that holds the token and does not parse", reason: requestReason(answerreason.LocationUnparsed),
				raw: "HTTP/1.1 302 Found\r\nLocation: http://[" + echoed + "/\r\nContent-Length: 0\r\n\r\n"},
			{name: "has a status code that is the token", reason: unread, raw: "HTTP/1.1 2" + echoed + " OK\r\nContent-Length: 0\r\n\r\n"},
			{name: "has a header line that holds the token", reason: unread, raw: "HTTP/1.1 200 OK\r\n" + echoed + "\r\nContent-Length: 0\r\n\r\n"},
			{name: "ends early under a status line with the token", reason: unread,
				raw: "HTTP/1.1 200 " + echoed + "\r\nContent-Type: application/json\r\nContent-Length: 80\r\n\r\n{\"holder\":\"" + echoed},
			{name: "ends in a trailer line that does not parse", reason: unread, raw: chunked("200 OK", "", `{"holder":"`+echoed+`"}`)},
			{name: "closes the connection before it answers", reason: requestReason(answerreason.Unanswered)},
		} {
			c := probeCase{name: service.name + " " + malformed.name, service: service.refusing, diagnostic: malformed.reason, echo: true, answeredAt: service.request}
			if malformed.answer != nil {
				c.refusals, c.decodedAs = map[int]refusal{service.request: *malformed.answer}, service.decodedAs
			} else {
				c.raw = map[int]string{service.request: malformed.raw}
			}
			cases = append(cases, c)
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests, echoes, refusedBodies []string
			var dials int
			token := cmp.Or(tc.issued, brokerToken)
			// The broker client's clock moves only when a late answer moves it, so no case depends
			// on how fast the test runs.
			clock := &probeClock{now: time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)}
			priorNow := probeCredentialsNow
			probeCredentialsNow = clock.Now
			t.Cleanup(func() { probeCredentialsNow = priorNow })
			// presentedBy is the credential request r presents: the subject token of a trade, and
			// the broker token otherwise.
			presentedBy := func(r *http.Request) string {
				if r.Method+" "+r.URL.Path == trade {
					return r.PostFormValue("subject_token")
				}
				return strings.TrimPrefix(r.Header.Get("Authorization"), "DPoP ")
			}
			// echoing is text with credential where it marks one, and the time where it marks soon.
			echoing := func(text, credential string) string {
				var percent, escaped strings.Builder
				for _, b := range []byte(credential) {
					fmt.Fprintf(&percent, "%%%02X", b)
				}
				for _, r := range credential {
					fmt.Fprintf(&escaped, `\u%04x`, r)
				}
				return strings.NewReplacer(echoed, credential, encoded, percent.String()+" "+escaped.String()+" "+base64.StdEncoding.EncodeToString([]byte(credential)),
					soon, clock.Now().Add(3*time.Second).Format(time.RFC3339)).Replace(text)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.Method + " " + r.URL.Path
				mu.Lock()
				requests = append(requests, key)
				request := len(requests)
				refused, found := tc.refusals[request]
				if key == trade && len(requests) > 1 && !found {
					token = replacementToken
				}
				presented := token
				mu.Unlock()
				if request == tc.late {
					clock.advance(lateBy)
				}
				w.Header().Set("Content-Type", "application/json")
				if answer, ok := tc.raw[request]; ok {
					credential := presentedBy(r)
					mu.Lock()
					echoes = append(echoes, credential)
					mu.Unlock()
					rawAnswer(t, w, echoing(answer, credential))
					return
				}
				if key != trade {
					if r.Header.Get("Authorization") != "DPoP "+presented || r.Header.Get("DPoP") == "" {
						t.Errorf("%s did not present the broker token with a proof", key)
					}
					if _, declared := r.Header[http.CanonicalHeaderKey(dispatch.DaemonContractHeader)]; declared {
						t.Errorf("%s declared the daemon contract", key)
					}
				}
				if found {
					credential := presentedBy(r)
					if tc.echo {
						mu.Lock()
						echoes = append(echoes, credential)
						mu.Unlock()
					}
					refused.body = echoing(refused.body, credential)
					mu.Lock()
					refusedBodies = append(refusedBodies, refused.body)
					mu.Unlock()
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
				mu.Lock()
				dials++
				failed := dials == tc.dialFails
				mu.Unlock()
				if failed {
					return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New(serviceWords)}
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
			var stdout, stderr, logged bytes.Buffer
			priorLog := log.Writer()
			log.SetOutput(&logged)
			code := run(ctx, []string{"legion", "probe-credentials", "--config", put("legion.yaml", config)}, &stdout, &stderr)
			log.SetOutput(priorLog)
			wantCode := 0
			const prefix = "legion probe-credentials: "
			var refusing string
			for line := range strings.Lines(stderr.String()) {
				if text, ok := strings.CutPrefix(line, prefix); ok {
					refusing, _, _ = strings.Cut(text, ":")
				}
			}
			// A malformed answer of the shared table may be recovered from by asking again.
			if tc.service != "" && (tc.answeredAt == 0 || code != 0) {
				wantCode = 1
				if refusing != tc.service {
					t.Errorf("refusing service = %q, want %q", refusing, tc.service)
				}
			}
			if tc.decodedAs != nil {
				mu.Lock()
				bodies := slices.Clone(refusedBodies)
				mu.Unlock()
				if len(bodies) == 0 {
					t.Fatal("no refusal was sent, so there is no decoder reason to look for")
				}
				reason, fact, message := decoderReason(t, bodies[len(bodies)-1], tc.decodedAs())
				if !strings.Contains(stderr.String(), reason) || !strings.Contains(stderr.String(), fact) || strings.Contains(stderr.String(), message) {
					t.Errorf("stderr %q, want the decoder's reason %q naming %q, and not its message %q", stderr.String(), reason, fact, message)
				}
			}
			mu.Lock()
			echoedCredentials := slices.Clone(echoes)
			mu.Unlock()
			if tc.echo && (len(echoedCredentials) == 0 || slices.Contains(echoedCredentials, "")) {
				t.Fatalf("echoed credentials %q, want the credential of each refused request", echoedCredentials)
			}
			// printed is all the command printed: its two streams, and Go's standard logger.
			printed := stdout.String() + stderr.String() + logged.String()
			// carries is whether printed holds credential in a form a printer may give it.
			carries := func(credential string) bool {
				var lower, upper, escapedLower, escapedUpper strings.Builder
				for _, b := range []byte(credential) {
					fmt.Fprintf(&lower, "%%%02x", b)
					fmt.Fprintf(&upper, "%%%02X", b)
				}
				for _, r := range credential {
					fmt.Fprintf(&escapedLower, `\u%04x`, r)
					fmt.Fprintf(&escapedUpper, `\u%04X`, r)
				}
				return slices.ContainsFunc([]string{credential, url.QueryEscape(credential), lower.String(), upper.String(), escapedLower.String(), escapedUpper.String(),
					base64.StdEncoding.EncodeToString([]byte(credential)), base64.RawURLEncoding.EncodeToString([]byte(credential))},
					func(form string) bool { return strings.Contains(printed, form) })
			}
			for _, credential := range echoedCredentials {
				if carries(credential) {
					t.Fatal("the command printed the credential a refusal echoed")
				}
			}
			tokens := []string{brokerToken, replacementToken, podToken, bearerToken}
			if tc.issued != "" {
				tokens = append(tokens, tc.issued)
			}
			for _, token := range tokens {
				if carries(token) {
					t.Fatal("the command printed a token value")
				}
			}
			if strings.Contains(printed, serviceWords) {
				t.Errorf("the command printed words a service or the network chose:\n%s", printed)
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
					{"Dispatch", cmp.Or(tc.dispatch, strconv.Quote(dispatchSession))},
					{"Envoy listener", cmp.Or(tc.listener, strconv.Quote(listenerSession))},
				} {
					if !slices.ContainsFunc(lines, func(line string) bool {
						fields := strings.Fields(line)
						return strings.Contains(line, want.service) && slices.Contains(fields, "credential=broker") &&
							slices.Contains(fields, "session="+want.session)
					}) {
						t.Errorf("stdout = %q, want %s's broker credential and returned session %q", stdout.String(), want.service, want.session)
					}
				}
			} else if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want no credential results on refusal", stdout.String())
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case tc.answeredAt == 0 && !slices.Equal(requests, tc.requests):
				t.Errorf("requests = %v, want %v", requests, tc.requests)
			case tc.answeredAt != 0 && len(requests) < tc.answeredAt:
				t.Errorf("requests = %v, so the probe never asked for the malformed answer to request %d", requests, tc.answeredAt)
			}
		})
	}
}

// decoderReason is the reason the probe must print for body, an answer its service reads into
// into: the shared decode reason (answerreason.Decode) of Go's JSON decoder's error for that body.
// fact is what the decoder itself reports, the byte it stopped at or the type it wanted, which the
// reason must name; message is the decoder's own message, which quotes the answer.
func decoderReason(t *testing.T, body string, into any) (reason, fact, message string) {
	t.Helper()
	err := json.Unmarshal([]byte(body), into)
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return answerreason.Decode(err), strconv.FormatInt(syntax.Offset, 10), err.Error()
	case errors.As(err, &kind):
		return answerreason.Decode(err), kind.Type.String(), err.Error()
	}
	t.Fatalf("the answer %q decodes (%v), so the case tests no decoder reason", body, err)
	return "", "", ""
}

// probeClock is the broker client's clock in TestProbeCredentialsCommand, which moves only when
// the test moves it.
type probeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *probeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *probeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// rawAnswer writes answer on the request's connection as it is, and closes the connection.
func rawAnswer(t *testing.T, w http.ResponseWriter, answer string) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("take the connection to write the answer: %v", err)
		return
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, answer); err != nil {
		t.Errorf("write the answer: %v", err)
	}
}
