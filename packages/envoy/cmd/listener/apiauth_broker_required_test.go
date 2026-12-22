package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// A listener whose only credential is the broker token requires one only where it is bound off
// loopback and ENVOY_API_ALLOW_UNAUTHENTICATED is not 1: the flag keeps it serving the callers that
// hold none yet, and on loopback it serves its own machine as before. A listener that takes no
// broker token requires none, and one with a bearer or edge projects beside it already requires a
// credential, which this leaves as it was. Each listener that requires one passes the start check
// without the flag, and every other passes or fails it as before.
func TestAListenerRequiresABrokerTokenOffLoopbackWithoutTheFlag(t *testing.T) {
	t.Parallel()
	brokers := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        "http://broker.example",
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           "http://hub.example:9020",
	})
	onlyBrokers := listenerAPIAuth{brokers: brokers}
	for _, row := range []struct {
		name, host, allow    string
		auth                 listenerAPIAuth
		want, wantCredential bool
		wantStart            bool
	}{
		{name: "every IPv4 interface", host: "0.0.0.0", auth: onlyBrokers, want: true, wantCredential: true, wantStart: true},
		{name: "every IPv6 interface", host: "::", auth: onlyBrokers, want: true, wantCredential: true, wantStart: true},
		{name: "one address off loopback", host: "10.0.0.5", auth: onlyBrokers, want: true, wantCredential: true, wantStart: true},
		{name: "the flag", host: "0.0.0.0", allow: "1", auth: onlyBrokers, wantStart: true},
		{name: "a flag value other than 1", host: "0.0.0.0", allow: "true", auth: onlyBrokers, want: true, wantCredential: true, wantStart: true},
		{name: "loopback IPv4", host: "127.0.0.1", auth: onlyBrokers, wantStart: true},
		{name: "localhost", host: "localhost", auth: onlyBrokers, wantStart: true},
		{name: "beside the shared token", host: "0.0.0.0", auth: listenerAPIAuth{brokers: brokers, token: "expected-token"}, wantCredential: true, wantStart: true},
		{name: "as an edge listener", host: "0.0.0.0", auth: listenerAPIAuth{edgeTokens: agenttoken.New(agenttoken.Options{DispatchURL: "http://dispatch.example"})}, wantCredential: true, wantStart: true},
		{name: "no broker settings off loopback", host: "0.0.0.0"},
		{name: "no broker settings with the flag", host: "0.0.0.0", allow: "1", wantStart: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := config.Service{ListenHost: row.host}
			got := listenerRequiresBrokerToken(cfg, row.auth, row.allow)
			if got != row.want {
				t.Fatalf("listenerRequiresBrokerToken(%q, %q) = %t, want %t", row.host, row.allow, got, row.want)
			}
			auth := row.auth
			auth.brokerRequired = got
			if auth.requiresCredential() != row.wantCredential {
				t.Fatalf("requiresCredential = %t, want %t", auth.requiresCredential(), row.wantCredential)
			}
			if err := validateListenerAPIAuth(cfg, auth, row.allow); (err == nil) != row.wantStart {
				t.Fatalf("validateListenerAPIAuth = %v, want a start: %t", err, row.wantStart)
			}
		})
	}
}

// A listener that requires a broker token answers 401 to every request that presents no broker
// token it verifies, whatever its Authorization header or Host, as a request through a trusted
// proxy is answered, and serves one that does. The control is the same listener without the
// requirement: it serves the requests that present none, as credential none, and answers 421 to a
// Host it does not serve.
func TestAListenerThatRequiresABrokerTokenRefusesEveryOtherCredential(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-of-ses_required"
	broker.Says(token, sessionAnswer("ses_required", "ada@example.com", caller.JKT()))
	cluster := newClusterIssuer(t)
	allowed := []string{"hub.internal.example"}
	for _, row := range []struct {
		name               string
		authorization      string
		host               string
		dpop               bool
		required, wantOpen int
	}{
		{name: "no credential", required: http.StatusUnauthorized, wantOpen: http.StatusNoContent},
		{name: "a made-up bearer", authorization: "Bearer not-a-token", required: http.StatusUnauthorized, wantOpen: http.StatusNoContent},
		{name: "an identity token of an issuer it does not take", authorization: "Bearer " + cluster.token(t, listenerListedSubject), required: http.StatusUnauthorized, wantOpen: http.StatusNoContent},
		{name: "no credential for a Host it does not serve", host: "evil.example", required: http.StatusUnauthorized, wantOpen: http.StatusMisdirectedRequest},
		{name: "a broker token the broker accepts", dpop: true, required: http.StatusNoContent, wantOpen: http.StatusNoContent},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, required := range []bool{true, false} {
				var request *http.Request
				if row.dpop {
					request = brokerTokenRequest(t, caller, http.MethodGet, "/v1/sessions", token, "")
				} else {
					request = bearerRequest("/v1/sessions", row.authorization)
				}
				if row.host != "" {
					request.Host = row.host
				}
				auth := listenerAPIAuth{brokers: listenerBrokerTokens(t, broker), brokerRequired: required, allowedHosts: allowed,
					logger: logging.NewWithWriter("test-machine", &logtest.Buffer{})}
				recorder := httptest.NewRecorder()
				apiAuth(auth, served).ServeHTTP(recorder, request)
				want := row.wantOpen
				if required {
					want = row.required
				}
				if recorder.Code != want {
					t.Fatalf("brokerRequired %t: status = %d, want %d; body = %s", required, recorder.Code, want, recorder.Body.String())
				}
			}
		})
	}
}

// Each caller address has a minute of its own: an admission from a second address inside the
// first's minute logs at once, naming its User-Agent cut to admissionUserAgentBytes, while a second
// admission from the first address, on another port, is held. Once a minute has passed, an address
// that holds nothing is forgotten, and one with an admission still to report is kept until its next
// line reports it.
func TestAdmissionWarningsKeepAMinuteForEachCaller(t *testing.T) {
	t.Parallel()
	clock := time.Unix(0, 0)
	warnings := newAdmissionWarnings(func() time.Time { return clock })
	var logged logtest.Buffer
	logger := logging.NewWithWriter("test-machine", &logged)
	admit := func(remote, agent string) {
		request := bearerRequest("/v1/sessions", "")
		request.RemoteAddr = remote
		request.Header.Set("User-Agent", agent)
		warnings.admitted(logger, credentialNone, "/v1/sessions", request)
	}
	long := strings.Repeat("€", 100)
	admit("100.64.0.21:40021", "first/1")
	admit("100.64.0.21:40099", "first/1")
	admit("100.64.0.22:40022", long)
	clock = clock.Add(admissionWarnEvery)
	admit("100.64.0.23:40023", "third/3")
	if _, kept := warnings.windows[admissionKey{credentialNone, "100.64.0.22"}]; kept {
		t.Errorf("an address whose minute passed with nothing held is still kept: %v", warnings.windows)
	}
	if window := warnings.windows[admissionKey{credentialNone, "100.64.0.21"}]; window.held != 1 {
		t.Errorf("the first address's window = %+v, want its held admission kept", window)
	}
	admit("100.64.0.21:40021", "first/1")

	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logged.String()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a line that is not JSON: %q", line)
		}
		lines = append(lines, record)
	}
	want := []map[string]any{
		{"remote": "100.64.0.21:40021", "user_agent": "first/1", "held": float64(0)},
		{"remote": "100.64.0.22:40022", "user_agent": strings.Repeat("€", admissionUserAgentBytes/len("€")), "held": float64(0)},
		{"remote": "100.64.0.23:40023", "user_agent": "third/3", "held": float64(0)},
		{"remote": "100.64.0.21:40021", "user_agent": "first/1", "held": float64(1)},
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d: %s", len(lines), len(want), logged.String())
	}
	for i, fields := range want {
		fields["msg"], fields["credential"], fields["path"] = openAdmittedMessage, credentialNone, "/v1/sessions"
		assertRecordFields(t, lines[i], fields)
	}
}

// Addresses that each call twice inside their minute and never again leave nothing behind: two
// minutes after an address's last line its window is dropped, and the admission it held is reported
// in a line of its own, marked idle, so the warnings keep only the callers of the last minutes and
// still account for every admission.
func TestAdmissionWarningsForgetCallersThatLeft(t *testing.T) {
	t.Parallel()
	clock := time.Unix(0, 0)
	warnings := newAdmissionWarnings(func() time.Time { return clock })
	var logged logtest.Buffer
	logger := logging.NewWithWriter("test-machine", &logged)
	admit := func(remote string) {
		request := bearerRequest("/v1/sessions", "")
		request.RemoteAddr = remote
		warnings.admitted(logger, credentialNone, "/v1/sessions", request)
	}
	const callers = 2000
	for i := range callers {
		remote := fmt.Sprintf("[fd00:1159::%x]:40000", i)
		admit(remote)
		admit(remote)
	}
	clock = clock.Add(10 * time.Minute)
	admit("[fd00:1159::ffff:1]:40000")
	if len(warnings.windows) != 1 {
		t.Errorf("ten minutes after %d callers left, the warnings keep %d windows, want the one caller of this minute", callers, len(warnings.windows))
	}
	opened, idle, held := 0, 0, 0
	for line := range strings.SplitSeq(strings.TrimSpace(logged.String()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a line that is not JSON: %q", line)
		}
		if record["idle"] == true {
			idle++
		} else {
			opened++
		}
		count, _ := record["held"].(float64)
		held += int(count)
	}
	if opened != callers+1 || idle != callers || opened+held != 2*callers+1 {
		t.Errorf("%d lines that each record an admission, %d idle lines and %d held admissions, want %d, %d and %d admissions in all",
			opened, idle, held, callers+1, callers, 2*callers+1)
	}
}
