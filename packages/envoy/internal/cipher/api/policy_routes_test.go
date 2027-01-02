package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestEveryRouteIsClassifiedForThePolicyLine names why each route outside policyRoutes writes no
// completion line, and fails on a route that is on neither side or on both, so a new row of routes
// cannot go uncounted unnoticed.
// If this test fails because it is brittle, delete it.
func TestEveryRouteIsClassifiedForThePolicyLine(t *testing.T) {
	t.Parallel()
	other := map[string][]string{
		"the broker's own OAuth tokens and their registrations, which no policy decides, or whose answer goes on without it": {
			"GET /.well-known/oauth-authorization-server",
			"POST /v1/oauth/device_authorization",
			"POST /v1/oauth/introspect",
			"POST /v1/oauth/introspect/batch",
			"POST /v1/oauth/revoke",
			"POST /v1/oauth/exchange/pane-sessions/release",
		},
		"Dispatch's notice ends the stored grants and tokens it names without consulting the current policy": {
			"POST /v1/access-losses",
		},
		"a token that the hub alone takes: Dispatch and the broker's own settings decide it, and no policy or grant changes the answer": {
			"POST /v1/session-tokens",
		},
		"a machine login read or ended by a caller no policy proves: ending one ends its grants, and no grant or decision changes its answer": {
			"POST /v1/machine-logins/lookup",
			"GET /v1/launcher-credentials",
			"POST /v1/launcher-credentials/{id}/revoke-by-approver",
		},
		"a person's sign-ins and accounts": {
			"GET /v1/person-signins",
			"POST /v1/person-signins/{id}/revoke",
			"POST /v1/person-subjects/revoke",
			"GET /signin/callback",
			"POST /signin/logout",
			"GET /signin/status",
		},
		"the NATS writer hold's signed rows": {
			"GET /v1/nats-hold",
			"PUT /v1/nats-hold",
			"POST /v1/nats-hold/restore",
			"PUT /v1/nats-hold/records",
			"GET /v1/nats-hold/records",
			"DELETE /v1/nats-hold/records",
			"PUT /v1/nats-hold/cutover",
			"GET /v1/nats-hold/cutover",
		},
		"ending a pod or account uses the NATS operator entry and writes to the login database": {
			"POST /v1/nats/ends",
		},
		"reading or moving session mail paths uses the NATS operator and mover entries, stack path settings and the login database": {
			"GET /v1/nats/sessions/{session}/path",
			"PUT /v1/nats/sessions/{session}/path",
			"GET /v1/nats/sessions",
		},
		"a period closed at least an hour ago, whose rows no later decision changes": {
			"GET /v1/grant-log",
		},
		"Dispatch's answer about a project": {
			"GET /v1/project-repositories",
		},
		"the group sync writes a stored snapshot that no admission decision reads": {
			"PUT /v1/groups",
		},
		"the broker's configuration, answered 200 whatever revision is committed, so it shows nothing of an activation": {
			"GET /v1/settings",
		},
		"a health check": {
			"GET /healthz",
		},
		"a static asset": {
			"GET /approve/assets/approve.css",
		},
	}
	reasons := map[string]string{}
	for reason, names := range other {
		for _, name := range names {
			reasons[name] = reason
		}
	}
	mounted := map[string]bool{}
	for _, route := range routes() {
		name := route.Method + " " + route.Pattern
		mounted[name] = true
		if sensitive, reason := slices.Contains(policyRoutes, name), reasons[name]; sensitive == (reason != "") {
			t.Errorf("%s: in policyRoutes %t, and the reason it is not is %q; want exactly one", name, sensitive, reason)
		}
	}
	for _, name := range slices.Concat(policyRoutes, slices.Sorted(maps.Keys(reasons))) {
		if !mounted[name] {
			t.Errorf("%s is classified and is no route", name)
		}
	}
}

// TestAPolicyThatCannotBeUsedAnswersTheCodesARouteDeclares: a process behind the committed policy answers
// 503 POLICY_STALE on the routes that declare it, and on every other route the failure that route
// declares, in both cases without the error's own words. Any other error is left to the route.
func TestAPolicyThatCannotBeUsedAnswersTheCodesARouteDeclares(t *testing.T) {
	t.Parallel()
	behind := fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale)
	for _, row := range []struct {
		name   string
		write  func(http.ResponseWriter, string, error) bool
		status int
		code   string
	}{
		{"a route that declares POLICY_STALE", writePolicyStale, http.StatusServiceUnavailable, "POLICY_STALE"},
		{"a route that does not", writePolicyUnusable, http.StatusInternalServerError, "INTERNAL"},
	} {
		w := httptest.NewRecorder()
		if row.write(w, "revoke grant", io.ErrUnexpectedEOF) || w.Body.Len() != 0 {
			t.Errorf("%s: another error was answered %d %s; want it left to the route", row.name, w.Code, w.Body)
		}
		if !row.write(w, "revoke grant", behind) || w.Code != row.status ||
			!strings.Contains(w.Body.String(), `"`+row.code+`"`) || strings.Contains(w.Body.String(), "head revision 8") {
			t.Errorf("%s answered %d %s; want %d %s, and no revision", row.name, w.Code, w.Body, row.status, row.code)
		}
	}
}

// policyLineOf serves one request for target on route, mounted as Register mounts it and inside the
// answer recorder as cmd/cipherd serves it, and answers the completion lines it wrote.
func policyLineOf(t *testing.T, completions answer.PolicyCompletions, route apiRoute, target string) (*httptest.ResponseRecorder, []map[string]any) {
	t.Helper()
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	mux := http.NewServeMux()
	mux.HandleFunc(route.Method+" "+route.Pattern, (&server{deps: Deps{PolicyCompletions: completions}}).handle(route))
	w := httptest.NewRecorder()
	answer.Middleware(mux, answer.NewAnswers(metrics.New())).ServeHTTP(w, httptest.NewRequest(route.Method, target, nil))
	var lines []map[string]any
	for _, record := range capture.Records() {
		if record.Message != answer.PolicyCompletedMessage {
			continue
		}
		if record.Level != slog.LevelInfo {
			t.Errorf("the completion line is at %v, want INFO", record.Level)
		}
		line := map[string]any{}
		record.Attrs(func(a slog.Attr) bool { line[a.Key] = a.Value.Any(); return true })
		lines = append(lines, line)
	}
	return w, lines
}

// TestAPolicyRouteWritesOneCompletionLine serves each kind of answer the policy-sensitive routes
// write through the package's own writers, behind a caller each row lets through, and compares the
// line whole. The path's id is in no field.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAPolicyRouteWritesOneCompletionLine(t *testing.T) {
	const id = "5f0c1f0e-3a52-4a58-9a3a-0f6f2b1d7c11"
	completions := answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
		Clock: clocktest.New(time.Date(2026, time.November, 8, 2, 4, 5, 60, time.UTC)),
		Head:  func() policyrev.Head { return policyrev.Head{Revision: 7, ProfileGeneration: 3} }}
	for _, row := range []struct {
		name, method, pattern, target string
		serve                         func(w http.ResponseWriter)
		held                          bool
		status                        int
		outcome, code                 string
		revision, generation          string
		request                       string
	}{
		{name: "a request that is answered", method: http.MethodPost, pattern: "/v1/requests", target: "/v1/requests",
			serve: func(w http.ResponseWriter) {
				answer.PolicyAnswerOf(w).NoteRequest(id)
				writeJSON(w, http.StatusOK, createRequestResponse{RequestID: id, State: "granted"})
			},
			status: http.StatusOK, outcome: "answered", revision: "7", generation: "3", request: id},
		{name: "a release the policy is too old for", method: http.MethodPost, pattern: "/v1/grants/{id}/values", target: "/v1/grants/" + id + "/values",
			serve: func(w http.ResponseWriter) {
				writePolicyStale(w, "read grant values", fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale))
			},
			status: http.StatusServiceUnavailable, outcome: "refused", code: "POLICY_STALE"},
		{name: "a revoke the policy is too old for, on a route that does not declare the code", method: http.MethodPost, pattern: "/v1/grants/{id}/revoke", target: "/v1/grants/" + id + "/revoke",
			serve: func(w http.ResponseWriter) {
				writePolicyUnusable(w, "revoke grant", fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale))
			},
			status: http.StatusInternalServerError, outcome: "refused", code: "POLICY_STALE"},
		{name: "a revoke whose caller left while the head was read", method: http.MethodPost, pattern: "/v1/grants/{id}/revoke", target: "/v1/grants/" + id + "/revoke",
			serve: func(w http.ResponseWriter) {
				writePolicyUnusable(w, "revoke grant", fmt.Errorf("%w: %w", policy.ErrPolicyStale, context.Canceled))
			},
			status: http.StatusInternalServerError, outcome: "refused", code: "INTERNAL", revision: "7", generation: "3"},
		{name: "a decision the approval page is too old for", method: http.MethodPost, pattern: "/approve", target: "/approve",
			serve: func(w http.ResponseWriter) {
				answer.FromWriter(w).NoteCode("POLICY_STALE")
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, "<p>Policy behind</p>")
			},
			status: http.StatusServiceUnavailable, outcome: "refused", code: "POLICY_STALE"},
		{name: "a refusal that names an approval page", method: http.MethodPost, pattern: "/v1/credential-requests/{record}/approve", target: "/v1/credential-requests/" + id + "/approve",
			serve: func(w http.ResponseWriter) {
				writePageRefusal(w, http.StatusForbidden, "DECIDE_ON_BROKER_PAGE", "decide it there", "https://broker.example/approve/"+id)
			},
			status: http.StatusForbidden, outcome: "refused", code: "DECIDE_ON_BROKER_PAGE", revision: "7", generation: "3"},
		{name: "GitHub's own refusal of an App operation", method: http.MethodPost, pattern: "/v1/github/app-operations", target: "/v1/github/app-operations",
			serve: func(w http.ResponseWriter) {
				writeCarried(w, http.StatusNotFound, http.Header{"Content-Type": {"application/json"}}, []byte(`{"message":"Not Found"}`))
			},
			status: http.StatusNotFound, outcome: "answered", revision: "7", generation: "3"},
		{name: "a caller the hold step refuses", method: http.MethodGet, pattern: "/v1/requests/{id}", target: "/v1/requests/" + id, held: true,
			serve:  func(http.ResponseWriter) { t.Error("a held caller reached the handler") },
			status: http.StatusForbidden, outcome: "refused", code: "MEMBERSHIP_HELD"},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := public(func(_ *server, w http.ResponseWriter, _ *http.Request) { row.serve(w) })
			if row.held {
				handler.hold = func(_ *server, w http.ResponseWriter, _ *http.Request, _ caller) bool {
					writeError(w, http.StatusForbidden, "MEMBERSHIP_HELD", "held")
					return true
				}
			}
			want := map[string]any{"route": row.method + " " + row.pattern, "outcome": row.outcome, "code": row.code,
				"policy_revision": row.revision, "generation": row.generation, "process": "process-1", "pod": "broker-1",
				"started_at": "2026-11-08T02:04:05.00000006Z", "started_policy_revision": "7"}
			if row.request != "" {
				want["request_id"] = row.request
			}
			w, lines := policyLineOf(t, completions, apiRoute{Method: row.method, Pattern: row.pattern, Handler: handler}, row.target)
			if w.Code != row.status {
				t.Errorf("the answer is %d, want %d", w.Code, row.status)
			}
			if len(lines) != 1 || !reflect.DeepEqual(lines[0], want) {
				t.Errorf("the completion lines are %v, want one: %v", lines, want)
			}
		})
	}
}

// TestAPolicyLineStartsBeforeItsCallerIsAuthenticated moves the clock and the policy in the hold
// step, which runs after the caller is authenticated and before the handler: the line names the
// time and the revision from before it, and the later revision the handler decided under. The
// second row's handler sees the policy move again, so nothing says what it decided under.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAPolicyLineStartsBeforeItsCallerIsAuthenticated(t *testing.T) {
	for _, row := range []struct {
		name                 string
		movesAgain           bool
		revision, generation string
	}{
		{"a policy that moved before the handler", false, "8", "4"},
		{"a policy that moved again in the handler", true, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Date(2026, time.November, 8, 2, 4, 5, 0, time.UTC))
			head := policyrev.Head{Revision: 7, ProfileGeneration: 3}
			handler := public(func(_ *server, w http.ResponseWriter, _ *http.Request) {
				if row.movesAgain {
					head = policyrev.Head{Revision: 9, ProfileGeneration: 4}
				}
				writeJSON(w, http.StatusOK, stateResponse{State: "revoked"})
			})
			handler.hold = func(*server, http.ResponseWriter, *http.Request, caller) bool {
				fake.Advance(time.Second)
				head = policyrev.Head{Revision: 8, ProfileGeneration: 4}
				return false
			}
			_, lines := policyLineOf(t, answer.PolicyCompletions{Clock: fake, Head: func() policyrev.Head { return head }},
				apiRoute{Method: http.MethodPost, Pattern: "/v1/grants/{id}/revoke", Handler: handler}, "/v1/grants/g/revoke")
			want := map[string]any{"route": "POST /v1/grants/{id}/revoke", "outcome": "answered", "code": "",
				"policy_revision": row.revision, "generation": row.generation, "process": "", "pod": "",
				"started_at": "2026-11-08T02:04:05Z", "started_policy_revision": "7"}
			if len(lines) != 1 || !reflect.DeepEqual(lines[0], want) {
				t.Errorf("the completion lines are %v, want one: %v", lines, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAHealthCheckThatIsPolicyStaleWritesNoCompletionLine(t *testing.T) {
	stale := public(func(_ *server, w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusServiceUnavailable, "POLICY_STALE", "behind")
	})
	w, lines := policyLineOf(t, answer.PolicyCompletions{}, apiRoute{Method: http.MethodGet, Pattern: "/healthz", Handler: stale}, "/healthz")
	if w.Code != http.StatusServiceUnavailable || len(lines) != 0 {
		t.Errorf("the health check answered %d and wrote %v, want 503 and no line", w.Code, lines)
	}
}
