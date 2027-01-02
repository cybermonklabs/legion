package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/credentialform"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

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

func TestARefusedCredentialIsRecordedOnceForEachCallerAndMinute(t *testing.T) {
	t.Parallel()
	const wrong = "a-wrong-shared-token"
	for _, row := range []struct {
		name, message string
		auth          listenerAPIAuth
	}{
		{"a listener with a shared token", refusedCredentialMessage, listenerAPIAuth{token: "the-shared-token"}},
		{"a listener that requires a broker token", refusedWithoutBrokerMessage, listenerAPIAuth{brokerRequired: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := clocktest.New(time.Unix(0, 0))
			var logged logtest.Buffer
			row.auth.clock, row.auth.logger = now, logging.NewWithWriter("test-machine", &logged)
			handler := apiAuth(row.auth, served)
			refused := func() {
				t.Helper()
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, bearerRequest("/v1/sessions", "Bearer "+wrong))
				if answer.Code != http.StatusUnauthorized {
					t.Fatalf("a wrong token answered %d %s, want 401", answer.Code, answer.Body)
				}
			}
			refused()
			refused()
			lines := logRecordsOf(logged.String(), row.message)
			if len(lines) != 1 {
				t.Fatalf("two refusals of one caller within a minute wrote %d lines %q, want 1:\n%s", len(lines), row.message, logged.String())
			}
			assertRecordFields(t, lines[0], map[string]any{"level": "WARN", "presented": "bearer", "remote": "192.0.2.1:1234", "held": float64(0)})
			now.Set(time.Unix(0, 0).Add(admissionWarnEvery))
			refused()
			lines = logRecordsOf(logged.String(), row.message)
			if len(lines) != 2 {
				t.Fatalf("a refusal a minute later made %d lines %q, want 2:\n%s", len(lines), row.message, logged.String())
			}
			assertRecordFields(t, lines[1], map[string]any{"held": float64(1)})
			if strings.Contains(logged.String(), wrong) {
				t.Fatalf("the log holds the refused token:\n%s", logged.String())
			}
		})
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
