package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const (
	writerWriteError       = "writeError"
	writerPageRefusal      = "writePageRefusal"
	writerOAuthRefusal     = "oauth.WriteRefusal"
	writerOAuthLibrary     = "the OAuth provider's own writer"
	writerRefuseOrigin     = "refuseOrigin"
	writerPageMessage      = "the approval page's writeMessage"
	writerMuxNotFound      = "the mux's 404"
	writerMuxNotAllowed    = "the mux's 405"
	writersOfTheAPIPort    = 8
	answersThatWriteNoLine = 6
)

type answered struct {
	status int
	header http.Header
	body   []byte
}

func (a answered) id() string { return a.header.Get(answer.Header) }

func send(t *testing.T, client *http.Client, req *http.Request) answered {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", req.Method, req.URL.Path, err)
	}
	return answered{status: resp.StatusCode, header: resp.Header, body: body}
}

func request(t *testing.T, method, target string, body io.Reader, headers map[string]string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func jsonBody(t *testing.T, v any) io.Reader {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(raw)
}

func (ts *testServer) sessionCall(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any, headers map[string]string) *http.Request {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, method, ts.URL+path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"Proof": p, "Content-Type": "application/json"}
	for k, v := range headers {
		all[k] = v
	}
	return request(t, method, ts.URL+path, jsonBody(t, body), all)
}

func (ts *testServer) answersCounted(t *testing.T, labels string) int {
	t.Helper()
	w := httptest.NewRecorder()
	ts.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "broker_answers_total{"+labels+"} "); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("broker_answers_total{%s} is no count: %q", labels, value)
			}
			return n
		}
	}
	return 0
}

func refusalRecords(capture *logtest.Recorder, answerID string) []map[string]any {
	return answerRecords(capture, answer.RefusalMessage, answerID)
}

func answerRecords(capture *logtest.Recorder, message, answerID string) []map[string]any {
	var found []map[string]any
	for _, record := range capture.Records() {
		if record.Message != message {
			continue
		}
		fields := map[string]any{"level": record.Level}
		record.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.Any(); return true })
		if fields["answer_id"] == answerID {
			found = append(found, fields)
		}
	}
	return found
}

//nolint:paralleltest // logtest.SetDefault captures the process-wide logger.
func TestEnrollmentAnswerLogUsesProvedPersonAndMemberKind(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	const unavailable = "unavailable@example.com"
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{
		testApprover: projectaccess.MemberFull, restrictedMember: projectaccess.MemberRestricted, unavailable: "guest",
	})
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	})
	for _, row := range []struct {
		name, person, kind, reason, message string
		status                              int
	}{
		{"full member served", testApprover, "full", "", "", http.StatusCreated},
		{"limited member refused", restrictedMember, "limited", "RESTRICTED_MEMBER_ENROLLS_NOTHING",
			"a restricted member's machine login enrolls no session, and the broker releases no secret to that person's agents: " + restrictedMember + " is a restricted member", http.StatusForbidden},
		{"unrecognized membership", unavailable, "unknown", "MEMBER_KIND_UNCHECKABLE",
			"whether Dispatch calls " + unavailable + " a restricted member cannot be read: Dispatch answered a member kind this broker does not know", http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			id, key := ts.mintLauncherCredential(t, row.person, "example-enrollment-"+row.kind)
			target := ts.URL + "/v1/enrollments"
			signed, err := proof.SignLauncher(key, id, http.MethodPost, target, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			const correlation = "enrollment-correlation"
			body := jsonBody(t, map[string]any{
				"kind": "session", "runtime_id": "session-" + row.kind, "operator": row.person,
				"thumbprint": thumbprintOf(t, newSigningKey(t)),
			})
			got := send(t, http.DefaultClient, request(t, http.MethodPost, target, body, map[string]string{
				"Proof": signed, "Content-Type": "application/json", "X-Correlation-Id": correlation,
			}))
			if got.status != row.status || !idPattern(got.id()) || got.header.Get("Content-Type") != "application/json" {
				t.Fatalf("POST /v1/enrollments = %d %v %s, want %d with JSON and an answer ID", got.status, got.header, got.body, row.status)
			}
			message, level := "broker: answer served", slog.LevelInfo
			if row.reason != "" {
				fields := decode[map[string]string](t, got.body)
				want := map[string]string{"code": row.reason, "error": row.message}
				if got.status == http.StatusForbidden {
					want["answer_id"] = got.id()
				}
				if !maps.Equal(fields, want) {
					t.Errorf("refusal body = %v, want %v", fields, want)
				}
				message, level = answer.RefusalMessage, slog.LevelWarn
			}
			requireNoAttributionHeaders(t, got.header)
			if got.status == http.StatusServiceUnavailable {
				message := "broker: whether Dispatch calls a person a restricted member cannot be read, so the enrollment is refused"
				var matching []map[string]any
				for _, record := range capture.Records() {
					if record.Message == message {
						fields := map[string]any{"level": record.Level}
						record.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.Any(); return true })
						matching = append(matching, fields)
					}
				}
				requireAnswerAttribution(t, matching, map[string]any{
					"level": slog.LevelError, "person": row.person, "member_kind": row.kind, "reason": row.reason,
				})
				return
			}
			want := map[string]any{
				"level": level, "status": int64(row.status), "person": row.person, "member_kind": row.kind, "correlation_id": correlation,
			}
			if row.reason != "" {
				want["reason"] = row.reason
			}
			requireAnswerAttribution(t, answerRecords(capture, message, got.id()), want)
		})
	}
	public := send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+"/healthz", nil, nil))
	if public.status != http.StatusOK || !idPattern(public.id()) {
		t.Fatalf("a public health check = %d %v %s, want 200 and an answer ID", public.status, public.header, public.body)
	}
	if records := answerRecords(capture, "broker: answer served", public.id()); len(records) != 0 {
		t.Errorf("a public health check wrote %d served log records, want none", len(records))
	}
}

func requireNoAttributionHeaders(t *testing.T, headers http.Header) {
	t.Helper()
	for _, name := range []string{"Person", "Member-Kind", "Reason", "X-Broker-Person", "X-Broker-Member-Kind", "X-Broker-Reason"} {
		if headers.Get(name) != "" {
			t.Errorf("response exposed attribution in header %s", name)
		}
	}
}

var logPersonIDPattern = regexp.MustCompile(`^p_[0-9a-f]{16}$`)

func requireOpaqueLogPerson(t *testing.T, fields map[string]any, address string) string {
	t.Helper()
	id, _ := fields["person"].(string)
	if !logPersonIDPattern.MatchString(id) {
		t.Errorf("log person = %q, want an opaque ID", id)
	}
	if strings.Contains(strings.ToLower(fmt.Sprint(fields)), strings.ToLower(address)) {
		t.Errorf("log contains the fixture address: %v", fields)
	}
	return id
}

func requireAnswerAttribution(t *testing.T, records []map[string]any, want map[string]any) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("got %d matching log records, want one", len(records))
	}
	got := make(map[string]any, len(want))
	for field, value := range want {
		if field == "person" {
			got[field] = requireOpaqueLogPerson(t, records[0], value.(string))
			continue
		}
		got[field] = records[0][field]
		if got[field] != value {
			t.Errorf("log %s = %v, want %v", field, got[field], value)
		}
	}
	t.Logf("answer log fields: %v", got)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestEveryWriterOfTheAPIPortWritesOneRefusalRecord(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	var failDeviceLogin, draining atomic.Bool
	ts := newTestServerWith(t, func(d *api.Deps) {
		login := d.DeviceLogin
		d.DeviceLogin = func(ctx context.Context, form url.Values, userCode string) error {
			if failDeviceLogin.Load() {
				return errors.New("the device login's store went away")
			}
			return login(ctx, form, userCode)
		}
		d.Draining = draining.Load
		d.RereadLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1}
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
	})
	limited := newTestServerWith(t, func(d *api.Deps) { d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1} })

	enrollmentID, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	worker := ts.requestAs(t, key, enrollmentID, "WORKER_TOKEN")
	if worker.GrantID == nil {
		t.Fatalf("POST /v1/requests for WORKER_TOKEN = %+v, want an automatic grant", worker)
	}
	if released := send(t, http.DefaultClient, ts.sessionCall(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+*worker.GrantID+"/values", nil, nil)); released.status != http.StatusOK || !bytes.Contains(released.body, []byte("worker-v1")) {
		t.Fatalf("the release of WORKER_TOKEN = %d %s, want 200 with its value", released.status, released.body)
	}
	pending := ts.requestAs(t, key, enrollmentID, "DEEL_API_KEY")
	if pending.RecordID == nil {
		t.Fatalf("POST /v1/requests for DEEL_API_KEY = %+v, want a pending record", pending)
	}
	loginCode := ts.openMachineLogin(t, newSigningKey(t), testApprover, "example-host-refused")
	looked := decode[wireRecord](t, send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/machine-logins/lookup",
		jsonBody(t, map[string]any{"code": loginCode}), map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"})).body)
	const correlation = "a caller's own request id 7d9f"

	drove := map[string]bool{}
	for _, row := range []struct {
		writer, name string
		drive        func(t *testing.T) answered
		status       int
		code, route  string
		secrets      []string
		class        string
		caller       string
		correlation  string
		html, isJSON bool
	}{
		{
			writer: writerWriteError, name: "a session's request",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, ts.sessionCall(t, key, enrollmentID, http.MethodPost, "/v1/requests",
					map[string]any{"request": signAgentSecretRequest(t, newSigningKey(t), ts.URL, "need it", "DEEL_API_KEY", "SHARED_KEY"), "session_id": nil},
					map[string]string{"X-Correlation-Id": correlation}))
			},
			status: http.StatusBadRequest, code: "REQUEST_INVALID", route: "POST /v1/requests", secrets: []string{"DEEL_API_KEY", "SHARED_KEY"},
			class: answer.CallerSession, caller: enrollmentID, correlation: correlation, isJSON: true,
		},
		{
			writer: writerWriteError, name: "a grant's release",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, ts.sessionCall(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+*worker.GrantID+"/values",
					map[string]any{"github_app": map[string]any{"owner": "ada", "read_only": true}}, nil))
			},
			status: http.StatusBadRequest, code: "GITHUB_APP_FIELD_REMOVED", route: "POST /v1/grants/{id}/values", secrets: []string{"WORKER_TOKEN"},
			class: answer.CallerSession, caller: enrollmentID, isJSON: true,
		},
		{
			writer: writerWriteError, name: "raised in authentication",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+"/v1/enrollments/self", nil, nil))
			},
			status: http.StatusUnauthorized, code: "PROOF_INVALID", route: "GET /v1/enrollments/self",
			class: answer.CallerUnauthenticated, isJSON: true,
		},
		{
			writer: writerWriteError, name: "a listed account",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+"/v1/pending", nil, map[string]string{"Authorization": "Bearer " + ts.uiToken}))
			},
			status: http.StatusBadRequest, code: "APPROVER_REQUIRED", route: "GET /v1/pending",
			class: answer.CallerAccount, caller: dispatchCaller, isJSON: true,
		},
		{
			writer: writerWriteError, name: "a decision a listed caller relayed",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/credential-requests/"+looked.RecordID+"/approve",
					jsonBody(t, map[string]any{"approver": " "}), map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"}))
			},
			status: http.StatusBadRequest, code: "APPROVER_REQUIRED", route: "POST /v1/credential-requests/{record}/approve",
			class: answer.CallerAccount, caller: dispatchCaller, isJSON: true,
		},
		{
			writer: writerWriteError, name: "a decision by a listed caller without its power",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/credential-requests/"+looked.RecordID+"/approve",
					jsonBody(t, map[string]any{"approver": testApprover}), map[string]string{"Authorization": "Bearer " + ts.accountToken(t, listenerAccount, "", time.Hour), "Content-Type": "application/json"}))
			},
			status: http.StatusForbidden, code: "ACCOUNT_LACKS_POWER", route: "POST /v1/credential-requests/{record}/approve",
			class: answer.CallerUnauthenticated, isJSON: true,
		},
		{
			writer: writerWriteError, name: "a service's token login",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/launcher-credentials/token",
					jsonBody(t, map[string]any{"token": ts.accountToken(t, daemonAccount, uuid.NewString(), time.Hour), "request": "not a request object"}),
					map[string]string{"Content-Type": "application/json"}))
			},
			status: http.StatusBadRequest, code: "REQUEST_INVALID", route: "POST /v1/launcher-credentials/token",
			class: answer.CallerService, caller: "legion-daemon@legion-system/legion-daemon-test", isJSON: true,
		},
		{
			writer: writerPageRefusal, name: "a secret request decided off the broker's page",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/credential-requests/"+*pending.RecordID+"/approve", nil,
					map[string]string{"Authorization": "Bearer " + ts.uiToken}))
			},
			status: http.StatusForbidden, code: "DECIDE_ON_BROKER_PAGE", route: "POST /v1/credential-requests/{record}/approve",
			class: answer.CallerAccount, caller: dispatchCaller, isJSON: true,
		},
		{
			writer: writerOAuthRefusal, name: "a service's device login",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, deviceAuthorization(t, ts, newSigningKey(t), "legion-daemon"))
			},
			status: http.StatusBadRequest, code: "SERVICE_LOGS_IN_WITH_TOKEN", route: "POST /v1/oauth/device_authorization",
			class: answer.CallerPublic, isJSON: true,
		},
		{
			writer: writerOAuthLibrary, name: "a device code no login issued",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/oauth/token", strings.NewReader(tokenForm.Encode()),
					map[string]string{"Content-Type": "application/x-www-form-urlencoded"}))
			},
			status: http.StatusBadRequest, code: "invalid_grant", route: "POST /v1/oauth/token",
			class: answer.CallerPublic, caller: oauthwire.ClientID, isJSON: true,
		},
		{
			writer: writerRefuseOrigin, name: "a decision from another origin",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/approve", strings.NewReader("decision=approve"),
					map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://elsewhere.example"}))
			},
			status: http.StatusForbidden, code: "ORIGIN_REFUSED", route: "POST /approve",
			class: answer.CallerUnauthenticated, html: true,
		},
		{
			writer: writerPageMessage, name: "a page for no record id",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+"/approve/not-a-record", nil, nil))
			},
			status: http.StatusBadRequest, code: "RECORD_ID_INPUT", route: "GET /approve/{record}",
			class: answer.CallerUnauthenticated, html: true,
		},
		{
			writer: writerMuxNotFound, name: "a path no route serves",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+"/v1/nowhere", nil, nil))
			},
			status: http.StatusNotFound, code: "HTTP_404", class: answer.CallerPublic,
		},
		{
			writer: writerMuxNotAllowed, name: "a method the route does not take",
			drive: func(t *testing.T) answered {
				return send(t, http.DefaultClient, request(t, http.MethodDelete, ts.URL+"/v1/settings", nil, nil))
			},
			status: http.StatusMethodNotAllowed, code: "HTTP_405", class: answer.CallerPublic,
		},
	} {
		t.Run(row.writer+": "+row.name, func(t *testing.T) {
			labels := `outcome="refused",code="` + row.code + `",caller_class="` + row.class + `"`
			before := ts.answersCounted(t, labels)
			got := row.drive(t)
			drove[row.writer] = true
			id := got.id()
			if !idPattern(id) {
				t.Fatalf("%s: the answer carries %s %q, want an answer id (%d %s)", row.writer, answer.Header, id, got.status, got.body)
			}
			if got.status != row.status {
				t.Fatalf("%s: the answer is %d %s, want %d", row.writer, got.status, got.body, row.status)
			}
			var body map[string]any
			if row.isJSON {
				if err := json.Unmarshal(got.body, &body); err != nil {
					t.Fatalf("%s: the refusal is no JSON object: %v: %s", row.writer, err, got.body)
				}
				if body["answer_id"] != id {
					t.Errorf("%s: the body's answer_id is %v, want the header's %s: %s", row.writer, body["answer_id"], id, got.body)
				}
			}
			if row.html && !bytes.Contains(got.body, []byte("<code>"+id+"</code>")) {
				t.Errorf("%s: the refusal page does not print its answer id %s:\n%s", row.writer, id, got.body)
			}
			records := refusalRecords(capture, id)
			if len(records) != 1 {
				t.Fatalf("%s: the refusal wrote %d records under %q, want 1: %v", row.writer, len(records), answer.RefusalMessage, records)
			}
			record := records[0]
			secrets := row.secrets
			if secrets == nil {
				secrets = []string{}
			}
			want := map[string]any{
				"level": slog.LevelWarn, "status": int64(row.status), "code": row.code, "route": row.route,
				"caller_class": row.class, "caller": row.caller, "secrets": secrets,
			}
			if row.correlation != "" {
				want["correlation_id"] = row.correlation
			} else if sent, ok := record["correlation_id"]; ok {
				t.Errorf("%s: the record names correlation_id %v for a caller that sent none", row.writer, sent)
			}
			for field, value := range want {
				if fmt.Sprint(record[field]) != fmt.Sprint(value) {
					t.Errorf("%s: the record's %s is %v, want %v: %v", row.writer, field, record[field], value, record)
				}
			}
			if message, _ := body["error"].(string); body["code"] != nil && message != "" && strings.Contains(fmt.Sprint(record), message) {
				t.Errorf("%s: the record quotes the refusal's message %q: %v", row.writer, message, record)
			}
			if message, _ := body["error_description"].(string); message != "" && strings.Contains(fmt.Sprint(record), message) {
				t.Errorf("%s: the record quotes the refusal's description %q: %v", row.writer, message, record)
			}
			if after := ts.answersCounted(t, labels); after != before+1 {
				t.Errorf("%s: broker_answers_total{%s} went from %d to %d, want one more", row.writer, labels, before, after)
			}
		})
	}
	var missing []string
	for _, writer := range []string{writerWriteError, writerPageRefusal, writerOAuthRefusal, writerOAuthLibrary, writerRefuseOrigin, writerPageMessage, writerMuxNotFound, writerMuxNotAllowed} {
		if !drove[writer] {
			missing = append(missing, writer)
		}
	}
	if len(drove) < writersOfTheAPIPort || len(missing) != 0 {
		t.Fatalf("the table drove %d of the API port's %d writers; it never drove %v", len(drove), writersOfTheAPIPort, missing)
	}

	machineKey := newSigningKey(t)
	var deviceCode string
	silent := 0
	for _, row := range []struct {
		name   string
		server *testServer
		drive  func(t *testing.T) answered
		status int
		labels string
	}{
		{
			name: "a 500", server: ts,
			drive: func(t *testing.T) answered {
				failDeviceLogin.Store(true)
				defer failDeviceLogin.Store(false)
				return send(t, http.DefaultClient, deviceAuthorization(t, ts, newSigningKey(t), ""))
			},
			status: http.StatusInternalServerError, labels: `outcome="failed",code="HTTP_500",caller_class="public"`,
		},
		{
			name: "a 503", server: ts,
			drive: func(t *testing.T) answered {
				draining.Store(true)
				defer draining.Store(false)
				return send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+"/healthz", nil, nil))
			},
			status: http.StatusServiceUnavailable, labels: `outcome="failed",code="HTTP_503",caller_class="public"`,
		},
		{
			name: "a 429 of writeError", server: ts,
			drive: func(t *testing.T) answered {
				if first := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/secrets/WORKER_TOKEN/reread", nil, nil)); first.status != http.StatusAccepted {
					t.Fatalf("the first reread = %d %s, want 202", first.status, first.body)
				}
				return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/secrets/WORKER_TOKEN/reread", nil, nil))
			},
			status: http.StatusTooManyRequests, labels: `outcome="rate_limited",code="RATE_LIMITED",caller_class="public"`,
		},
		{
			name: "a 429 of the approval page", server: limited,
			drive: func(t *testing.T) answered {
				send(t, http.DefaultClient, request(t, http.MethodGet, limited.URL+"/approve/not-a-record", nil, nil))
				return send(t, http.DefaultClient, request(t, http.MethodGet, limited.URL+"/approve/not-a-record", nil, nil))
			},
			status: http.StatusTooManyRequests, labels: `outcome="rate_limited",code="RATE_LIMITED",caller_class="unauthenticated"`,
		},
		{
			name: "authorization_pending", server: ts,
			drive: func(t *testing.T) answered {
				authorized := send(t, http.DefaultClient, deviceAuthorization(t, ts, machineKey, ""))
				var codes map[string]any
				if err := json.Unmarshal(authorized.body, &codes); err != nil || authorized.status != http.StatusOK {
					t.Fatalf("device authorization = %d %s, want 200", authorized.status, authorized.body)
				}
				deviceCode, _ = codes["device_code"].(string)
				return pollToken(t, ts, machineKey, deviceCode)
			},
			status: http.StatusBadRequest, labels: `outcome="pending",code="authorization_pending",caller_class="public"`,
		},
		{
			name: "slow_down", server: ts,
			drive: func(t *testing.T) answered {
				return pollToken(t, ts, machineKey, deviceCode)
			},
			status: http.StatusBadRequest, labels: `outcome="rate_limited",code="slow_down",caller_class="public"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := row.server.answersCounted(t, row.labels)
			got := row.drive(t)
			silent++
			if !idPattern(got.id()) || got.status != row.status {
				t.Fatalf("%s: the answer is %d with id %q: %s, want %d with an answer id", row.name, got.status, got.id(), got.body, row.status)
			}
			if records := refusalRecords(capture, got.id()); len(records) != 0 {
				t.Errorf("%s: wrote %v, want no record", row.name, records)
			}
			if after := row.server.answersCounted(t, row.labels); after != before+1 {
				t.Errorf("%s: broker_answers_total{%s} went from %d to %d, want one more", row.name, row.labels, before, after)
			}
		})
	}
	if silent != answersThatWriteNoLine {
		t.Fatalf("the table drove %d answers that write no record, want %d", silent, answersThatWriteNoLine)
	}
	failed := 0
	for _, record := range capture.Records() {
		if record.Level == slog.LevelError && record.Message == "broker: OAuth request failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("the 500 left %d %q lines, want its writer's one", failed, "broker: OAuth request failed")
	}

	for _, value := range []string{"worker-v1", "deel-v1", "shared-v1"} {
		for _, record := range capture.Records() {
			text := record.Message
			record.Attrs(func(a slog.Attr) bool { text += " " + a.Key + "=" + fmt.Sprint(a.Value.Any()); return true })
			if strings.Contains(text, value) {
				t.Errorf("a record holds the stored value %q: %s", value, text)
			}
		}
	}
}

func TestARequestPendingRecordNamesTheSessionTheRequestReported(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set session_id = 'session-a' where id = $1`, enrollmentID); err != nil {
		t.Fatal(err)
	}
	first := signAgentSecretRequestFor(t, sessionKey, ts.URL, "two minutes", 120, "DEEL_API_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": first, "session_id": "session-a"})
	if status != http.StatusOK || decode[wireCreateRequestResponse](t, body).RecordID == nil {
		t.Fatalf("session-a's POST /v1/requests = %d %s, want a pending request", status, body)
	}
	for _, row := range []struct {
		name     string
		reported any
		want     any
	}{
		{name: "reporting session-b, which the enrollment did not record", reported: "session-b", want: "session-b"},
		{name: "reporting no session", reported: nil, want: nil},
		{name: "reporting a session with a right-to-left override", reported: "session\u202eb", want: nil},
	} {
		refused := signAgentSecretRequestFor(t, sessionKey, ts.URL, "five minutes", 300, "DEEL_API_KEY")
		status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": refused, "session_id": row.reported})
		var refusal struct {
			Code     string `json:"code"`
			AnswerID string `json:"answer_id"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusConflict || refusal.Code != "REQUEST_PENDING" || refusal.AnswerID == "" {
			t.Fatalf("the ask %s = %d %s, want 409 REQUEST_PENDING with an answer id", row.name, status, body)
		}
		records := refusalRecords(capture, refusal.AnswerID)
		if len(records) != 1 {
			t.Fatalf("the ask %s wrote %d records of its refusal, want one: %v", row.name, len(records), records)
		}
		if got := records[0]["session"]; got != row.want {
			t.Errorf("the record of the ask %s names the session %v, want %v, the value the request reported: %v", row.name, got, row.want, records[0])
		}
	}
}

func idPattern(id string) bool {
	if len(id) != 32 {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) })
}

func deviceAuthorization(t *testing.T, ts *testServer, key *ecdsa.PrivateKey, service string) *http.Request {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {jkt},
		"request": {signMachineLoginRequest(t, key, ts.URL, testApprover, "example-host-devbox", service)},
	}
	return request(t, http.MethodPost, ts.URL+"/v1/oauth/device_authorization", strings.NewReader(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
}

func pollToken(t *testing.T, ts *testServer, key *ecdsa.PrivateKey, deviceCode string) answered {
	t.Helper()
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {deviceCode}, "client_id": {oauthwire.ClientID}}
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return send(t, client, request(t, http.MethodPost, ts.URL+"/v1/oauth/token", strings.NewReader(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"}))
}
