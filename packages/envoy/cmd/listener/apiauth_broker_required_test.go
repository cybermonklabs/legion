package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire"
)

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
		{name: "as an edge listener", host: "0.0.0.0", auth: listenerAPIAuth{brokers: brokers, edgeProjects: []string{"PRIV"}}, wantCredential: true, wantStart: true},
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

func TestARegistrationRefusedForItsCredentialNamesWhatToInstall(t *testing.T) {
	t.Parallel()
	const install = "install example-plugin 2.0.0 or later"
	brokers := listenerBrokerTokens(t, ciphertokentest.NewStubBroker(t))
	const proxied = "10.129.0.7:40001"
	for _, row := range []struct {
		name, authorization, peer, refused string
		auth                               listenerAPIAuth
	}{
		{name: "no credential where a broker token is required", refused: "unauthorized",
			auth: listenerAPIAuth{brokers: brokers, brokerRequired: true}},
		{name: "a shared token that the listener no longer takes", authorization: "Bearer former-token", refused: "unauthorized",
			auth: listenerAPIAuth{brokers: brokers, brokerRequired: true}},
		{name: "no credential where a bearer is taken too", refused: "unauthorized",
			auth: listenerAPIAuth{brokers: brokers, token: "expected-token"}},
		{name: "no credential through a trusted proxy", peer: proxied, refused: proxiedNeedsBrokerToken,
			auth: listenerAPIAuth{brokers: brokers, trustedProxies: []netip.Prefix{trustedProxyRange}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, sent := range []struct{ path, install, want string }{
				{subscribeRoute, install, row.refused + ": " + install},
				{subscribeRoute, "", row.refused},
				{"/v1/sessions", install, row.refused},
			} {
				request := bearerRequest(sent.path, row.authorization)
				if row.peer != "" {
					request.RemoteAddr = row.peer
					request.Header.Set("X-Forwarded-For", forwardedFor("198.51.100.1"))
				}
				auth := row.auth
				auth.install, auth.logger = sent.install, logging.NewWithWriter("test-machine", &logtest.Buffer{})
				recorder := httptest.NewRecorder()
				apiAuth(auth, served).ServeHTTP(recorder, request)
				var answer listenerwire.APIError
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
					t.Fatalf("%s: body %s: %v", sent.path, recorder.Body, err)
				}
				if recorder.Code != http.StatusUnauthorized || answer.Error != sent.want {
					t.Errorf("%s with the line %q answered %d %q, want 401 %q", sent.path, sent.install, recorder.Code, answer.Error, sent.want)
				}
			}
		})
	}
}

func TestTheInstallLineIsOneShortLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, value, want string
		refused           bool
	}{
		{name: "unset"},
		{name: "a line with space around it", value: " example-plugin 2.0.0\n", want: "example-plugin 2.0.0"},
		{name: "the longest line", value: strings.Repeat("a", maxRegistrationInstall), want: strings.Repeat("a", maxRegistrationInstall)},
		{name: "a line past the bound", value: strings.Repeat("a", maxRegistrationInstall+1), refused: true},
		{name: "two lines", value: "example-plugin 2.0.0\nanother 3.0.0", refused: true},
	} {
		got, err := resolveRegistrationInstall(func(string) string { return row.value })
		if got != row.want || (err != nil) != row.refused {
			t.Errorf("%s: got %q and %v, want %q and a refusal: %t", row.name, got, err, row.want, row.refused)
		}
		if row.refused && !strings.Contains(err.Error(), registrationInstallEnvVar) {
			t.Errorf("%s: the refusal %q does not name %s", row.name, err, registrationInstallEnvVar)
		}
	}
}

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
		{"remote": "100.64.0.22:40022", "user_agent": strings.Repeat("€", callerTextBytes/len("€")), "held": float64(0)},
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

func TestAnAdmissionWarningMasksTheCredentialOfAUserAgent(t *testing.T) {
	t.Parallel()
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	upToTheMark := strings.Repeat("a", callerTextBytes-len(" ")-len(credentialform.Mark))
	planted := credentialformtest.Planteds(t)[0].Text
	for name, row := range map[string]struct{ agent, want string }{
		"whole":          {"client/1 " + planted + " (linux)", "client/1 " + credentialform.Mark + " (linux)"},
		"across the cut": {upToTheMark + " " + planted, upToTheMark + " " + credentialform.Mark},
	} {
		var logged logtest.Buffer
		handler := apiAuth(listenerAPIAuth{logger: logging.NewWithWriter("test-machine", &logged)}, served)
		request := bearerRequest("/v1/sessions", "")
		request.Header.Set("User-Agent", row.agent)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		if answer.Code != http.StatusNoContent {
			t.Fatalf("the open listener answered %d %s", answer.Code, answer.Body)
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(logged.String()), &record); err != nil {
			t.Fatalf("the warning is not one line of JSON: %q", logged.String())
		}
		if record["msg"] != openAdmittedMessage || record["user_agent"] != row.want {
			t.Errorf("a credential %s: the listener logs %q with the user agent %q, want %q", name, record["msg"], record["user_agent"], row.want)
		}
	}
}

func TestTheBrokersAnswerIsMaskedBeforeItIsCut(t *testing.T) {
	t.Parallel()
	upToTheMark := strings.Repeat("a", edgeRepositoryErrorExcerpt-len(" "+credentialform.Mark)) + " "
	if got, want := excerpt([]byte(upToTheMark+credentialformtest.Planteds(t)[0].Text)), upToTheMark+credentialform.Mark; got != want {
		t.Errorf("a credential across the cut is kept as %q, want %q", got, want)
	}
}

func TestAKeptFailureHoldsNoPartOfACredential(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		opening := planted.Text[:4]
		for near := range 600 {
			for _, text := range []string{
				strings.Repeat("a", near) + " " + planted.Text + " " + strings.Repeat("a", 600),
				strings.Repeat("a", 600) + " " + planted.Text + " " + strings.Repeat("a", near),
			} {
				if kept := keptFailure(errors.New(text)); strings.Contains(kept, opening) || strings.Contains(kept, "Secret") {
					t.Fatalf("%s with %d bytes between it and an end of the text is kept as %q", planted.Name, near, kept)
				}
			}
		}
	}
}

func TestALongTextOfACallerIsReadToABoundAlone(t *testing.T) {
	t.Parallel()
	const reads = 16 << 10
	token := "sk-ant-" + strings.Repeat("a", reads-100)
	long := token + " " + strings.Repeat("b", 1<<20)
	want := credentialform.Mark + " " + strings.Repeat("b", reads-len(token)-1)
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	open := func(logger *logging.Logger) http.Handler { return apiAuth(listenerAPIAuth{logger: logger}, served) }
	starting := func(logger *logging.Logger) http.Handler { return newStartingGate("v1", logger) }
	for _, row := range []struct {
		message, field string
		handler        func(logger *logging.Logger) http.Handler
		sent           func(r *http.Request)
	}{
		{openAdmittedMessage, "user_agent", open, func(r *http.Request) { r.Header.Set("User-Agent", long) }},
		{"listener: request for a host it does not serve", "host", open, func(r *http.Request) { r.Host = long }},
		{"listener: request for a host it does not serve", "path", open, func(r *http.Request) { r.Host, r.URL.Path = "other.example", long }},
		{"request refused while starting", "path", starting, func(r *http.Request) { r.URL.Path = long }},
		{"request refused while starting", "method", starting, func(r *http.Request) { r.Method = long }},
	} {
		var logged logtest.Buffer
		request := bearerRequest("/v1/sessions", "")
		row.sent(request)
		row.handler(logging.NewWithWriter("test-machine", &logged)).ServeHTTP(httptest.NewRecorder(), request)
		var record map[string]any
		if err := json.Unmarshal([]byte(logged.String()), &record); err != nil {
			t.Fatalf("%s: the log is not one line of JSON: %.300q", row.message, logged.String())
		}
		if got, _ := record[row.field].(string); record["msg"] != row.message || got != want {
			t.Errorf("%q holds the field %s of a caller with %d of its %d bytes, want %d", record["msg"], row.field, len(got), len(long), len(want))
		}
	}
}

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
