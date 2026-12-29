package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Each of the four error-only writers answers through one problem per error, and that problem
// is the refusal the writer writes: its status, its headers and its body's bytes. An error of
// another writer's kind that reaches writeHandlerError itself still answers 500, as it does today.
func TestEachErrorOnlyWriterAnswersItsProblem(t *testing.T) {
	t.Parallel()
	signIn, signInMessage := identity.Refusal(identity.ErrSignInUnavailable)
	noIdentity, noIdentityMessage := identity.Refusal(identity.ErrNoIdentity)
	plain := func(name, message string) string {
		return fmt.Sprintf(`{"code":%q,"error":%q}`+"\n", name, message)
	}
	scoped := errorf(apicode.NotFound, "no such thing")
	scoped.retryAfter, scoped.scope = 9, "issues:write"
	cases := []struct {
		name    string
		err     error
		write   func(*server, http.ResponseWriter, *http.Request, error)
		problem func(context.Context, error) (*routing.Problem, bool)
		status  int
		header  http.Header
		body    string
	}{
		{"a missing row", fmt.Errorf("read the issue: %w", pgx.ErrNoRows), (*server).writeHandlerError, handlerOnly,
			http.StatusNotFound, nil, plain("NOT_FOUND", "not found")},
		{"the refused document service", fmt.Errorf("open the room: %w", docs.ErrServiceUnavailable), (*server).writeHandlerError, handlerOnly,
			http.StatusServiceUnavailable, nil, plain("DOC_SERVICE_UNAVAILABLE", docs.ErrServiceUnavailable.Error())},
		{"a database fault", errors.New("connection reset by peer"), (*server).writeHandlerError, handlerOnly,
			http.StatusInternalServerError, nil, plain("INTERNAL", "internal server error")},
		{"a refusal with a retry and a scope", scoped, (*server).writeHandlerError, handlerOnly,
			http.StatusNotFound, http.Header{"Retry-After": {"9"}, "Www-Authenticate": {insufficientScopeChallenge("issues:write")}},
			plain("NOT_FOUND", "no such thing")},
		{"no identity", identity.ErrNoIdentity, (*server).writeAuthenticationError, authenticationProblem,
			noIdentity.Status(), nil, plain(noIdentity.Name(), noIdentityMessage)},
		{"sign-in unavailable", identity.ErrSignInUnavailable, (*server).writeAuthenticationError, authenticationProblem,
			signIn.Status(), nil, plain(signIn.Name(), signInMessage)},
		{"the listener unavailable", fmt.Errorf("list sessions: %w", envoy.ErrUnavailable), (*server).writeEnvoyError, envoyProblem,
			http.StatusServiceUnavailable, nil, plain("ENVOY_UNAVAILABLE", fmt.Errorf("list sessions: %w", envoy.ErrUnavailable).Error())},
		{"the listener refilling", &envoy.RefillingError{RetryAfter: "11"}, (*server).writeEnvoyError, envoyProblem,
			http.StatusServiceUnavailable, http.Header{"Retry-After": {"11"}}, plain("ENVOY_REFILLING", "The agent list is refilling. Try again in a moment.")},
		{"a refill with no Retry-After", &envoy.RefillingError{}, (*server).writeEnvoyError, envoyProblem,
			http.StatusServiceUnavailable, http.Header{"Retry-After": {envoyRefillingRetryAfter}}, plain("ENVOY_REFILLING", "The agent list is refilling. Try again in a moment.")},
		{"an envoy error writeHandlerError meets itself", &envoy.RefillingError{RetryAfter: "11"}, (*server).writeHandlerError, handlerOnly,
			http.StatusInternalServerError, nil, plain("INTERNAL", "internal server error")},
		{"an identity error writeHandlerError meets itself", identity.ErrNoIdentity, (*server).writeHandlerError, handlerOnly,
			http.StatusInternalServerError, nil, plain("INTERNAL", "internal server error")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/things", nil)
			request = request.WithContext(context.WithValue(request.Context(), mountKey{}, &mount{version: apiV2}))

			written := httptest.NewRecorder()
			c.write(&server{}, written, request, c.err)
			requireAnswered(t, "the writer", written.Code, written.Header(), written.Body.Bytes(), c.status, c.header, c.body)

			problem, mapped := c.problem(request.Context(), c.err)
			if !mapped {
				t.Fatal("the writer's problem does not map the error")
			}
			body := &bytes.Buffer{}
			if err := json.NewEncoder(body).Encode(problem); err != nil {
				t.Fatal(err)
			}
			requireAnswered(t, "the problem", problem.GetStatus(), problem.GetHeaders(), body.Bytes(), c.status, c.header, c.body)
		})
	}
}

// A refusal a module's handler returns (routing.CodeError) is answered as this package's own
// (apiError) with the same fields is: the same status, headers and bytes, at each version.
func TestAModulesRefusalAnswersAsAnAPIErrorDoes(t *testing.T) {
	t.Parallel()
	challenge := http.Header{"Www-Authenticate": {insufficientScopeChallenge("issues:write")}}
	for _, test := range []struct {
		name   string
		own    apiError
		module routing.CodeError
		v1, v2 writtenRefusal
		header http.Header
	}{
		{
			name:   "a plain code",
			own:    apiError{code: apicode.CapExceededTooLarge, message: "too <big>"},
			module: routing.CodeError{Code: apicode.CapExceededTooLarge, Message: "too <big>"},
			v1:     writtenRefusal{status: http.StatusRequestEntityTooLarge, body: `{"code":"CAP_EXCEEDED","error":"too \u003cbig\u003e"}` + "\n"},
			v2:     writtenRefusal{status: http.StatusRequestEntityTooLarge, body: `{"code":"REQUEST_TOO_LARGE","error":"too \u003cbig\u003e"}` + "\n"},
		},
		{
			name:   "a status override",
			own:    apiError{code: apicode.AnswerNotKept, message: "not kept", statusOverride: http.StatusTeapot},
			module: routing.CodeError{Code: apicode.AnswerNotKept, Message: "not kept", StatusOverride: http.StatusTeapot},
			v1:     writtenRefusal{status: http.StatusTeapot, body: `{"code":"ANSWER_NOT_KEPT","error":"not kept"}` + "\n"},
			v2:     writtenRefusal{status: http.StatusTeapot, body: `{"code":"ANSWER_NOT_KEPT","error":"not kept"}` + "\n"},
		},
		{
			name:   "a retry-after",
			own:    apiError{code: apicode.EnvoyUnavailable, message: "busy", retryAfter: 9},
			module: routing.CodeError{Code: apicode.EnvoyUnavailable, Message: "busy", RetryAfter: 9},
			v1:     writtenRefusal{status: http.StatusServiceUnavailable, body: `{"code":"ENVOY_UNAVAILABLE","error":"busy"}` + "\n"},
			v2:     writtenRefusal{status: http.StatusServiceUnavailable, body: `{"code":"ENVOY_UNAVAILABLE","error":"busy"}` + "\n"},
			header: http.Header{"Retry-After": {"9"}},
		},
		{
			name:   "a scope",
			own:    apiError{code: apicode.OAuthScopeRequired, message: "no scope", scope: "issues:write"},
			module: routing.CodeError{Code: apicode.OAuthScopeRequired, Message: "no scope", Scope: "issues:write"},
			v1:     writtenRefusal{status: http.StatusForbidden, body: `{"code":"OAUTH_SCOPE_REQUIRED","error":"no scope"}` + "\n"},
			v2:     writtenRefusal{status: http.StatusForbidden, body: `{"code":"OAUTH_SCOPE_REQUIRED","error":"no scope"}` + "\n"},
			header: challenge,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			for version, want := range map[apiVersion]writtenRefusal{apiV1: test.v1, apiV2: test.v2} {
				wantHeader := http.Header{"Content-Type": {"application/json"}}
				maps.Copy(wantHeader, test.header)
				for from, err := range map[string]error{
					"this package": fmt.Errorf("read the thing: %w", &test.own),
					"a module":     fmt.Errorf("read the thing: %w", &test.module),
				} {
					response := httptest.NewRecorder()
					withAPIVersion(version, func(w http.ResponseWriter, r *http.Request) {
						(&server{}).writeHandlerError(w, r, err)
					})(response, httptest.NewRequest(http.MethodGet, "/api/scratch", nil))
					if response.Code != want.status || response.Body.String() != want.body || !maps.EqualFunc(response.Header(), wantHeader, slices.Equal) {
						t.Errorf("version %d: the refusal of %s answered %d %v %q, want %d %v %q", version, from,
							response.Code, response.Header(), response.Body, want.status, wantHeader, want.body)
					}
				}
			}
		})
	}
}

// A typed handler returns its error, and Huma asks for its refusal once the handler has returned
// (ProblemFor): the answer is the one the error's own writer gives, at each version, and a fault's
// error line names the operation where the writer's names its handler.
func TestATypedHandlersErrorAnswersAsItsWriterDoes(t *testing.T) {
	t.Parallel()
	const operation = "getApiV2Things"
	signIn := brokerBrowserSignInRequiredRefusal.Code
	for _, test := range []struct {
		name   string
		err    error
		write  func(*server, http.ResponseWriter, *http.Request, error)
		status int
		sites  []string
	}{
		{"no identity", fmt.Errorf("resolve the caller: %w", identity.ErrNoIdentity), (*server).writeAuthenticationError, http.StatusUnauthorized, nil},
		{"sign-in unavailable", identity.ErrSignInUnavailable, (*server).writeAuthenticationError, http.StatusServiceUnavailable, nil},
		{"the listener refilling", &envoy.RefillingError{RetryAfter: "11"}, (*server).writeEnvoyError, http.StatusServiceUnavailable, nil},
		{"the listener unavailable", fmt.Errorf("list sessions: %w", envoy.ErrUnavailable), (*server).writeEnvoyError, http.StatusServiceUnavailable, nil},
		{"the broker refusing a lookup", &brokerLookupError{err: &cipher.Error{Status: signIn.Status(), Code: signIn.Name(), Body: json.RawMessage(`{"error":"sign in"}`)}},
			(*server).writeBrokerLookupError, signIn.Status(), nil},
		{"a missing row", fmt.Errorf("read the thing: %w", pgx.ErrNoRows), (*server).writeHandlerError, http.StatusNotFound, nil},
		{"a module's refusal with a scope", &routing.CodeError{Code: apicode.OAuthScopeRequired, Message: "no scope", Scope: "issues:write"}, (*server).writeHandlerError, http.StatusForbidden, nil},
		{"a fault", errors.New("connection reset by peer"), (*server).writeHandlerError, http.StatusInternalServerError, []string{operation}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, version := range []apiVersion{apiV1, apiV2} {
				logs := &logtest.Buffer{}
				served := &server{deps: Deps{Logger: slog.New(slog.NewJSONHandler(logs, nil))}}
				answer := func(handler http.HandlerFunc) *httptest.ResponseRecorder {
					response := httptest.NewRecorder()
					withAPIVersion(version, handler)(response, httptest.NewRequest(http.MethodGet, "/api/scratch", nil))
					return response
				}
				written := answer(func(w http.ResponseWriter, r *http.Request) { test.write(served, w, r, test.err) })
				before := logs.Len()
				typed := answer(served.withRequestValue(func(w http.ResponseWriter, r *http.Request) {
					writeProblem(w, ProblemFor(r.Context(), operation, test.err))
				}))
				if written.Code != test.status {
					t.Fatalf("version %d: the writer answered %d %s, want %d", version, written.Code, written.Body, test.status)
				}
				if !sameAnswer(typed, written) {
					t.Errorf("version %d: the typed handler's error answered %d %v %q, want its writer's %d %v %q",
						version, typed.Code, typed.Header(), typed.Body, written.Code, written.Header(), written.Body)
				}
				var sites []string
				for _, line := range logtest.JSONLines(t, logs.String()[before:]) {
					sites = append(sites, fmt.Sprint(line["site"]))
				}
				if !slices.Equal(sites, test.sites) {
					t.Errorf("version %d: the typed handler's error logged lines at %v, want %v", version, sites, test.sites)
				}
			}
		})
	}
}

// An operation called on a context that no server put its request value on has no mapping to answer
// with: whatever its error is, the refusal is a plain 500, and the log names the operation.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestATypedHandlersErrorWithNoRequestValueIsAPlain500(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no request value":                    t.Context(),
		"a request value that has no mapping": routing.WithRequest(t.Context(), &routing.Request{Version: 2}),
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if panicked := recover(); panicked != nil {
					t.Errorf("ProblemFor panicked: %v", panicked)
				}
			}()
			logs := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
			response := httptest.NewRecorder()
			writeProblem(response, ProblemFor(ctx, "getApiV2Things", pgx.ErrNoRows))
			requireAnswered(t, "the problem", response.Code, response.Header(), response.Body.Bytes(), http.StatusInternalServerError, nil,
				`{"code":"INTERNAL","error":"internal server error"}`+"\n")
			if lines := logtest.JSONLines(t, logs.String()); len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["site"] != "getApiV2Things" {
				t.Errorf("ProblemFor logged %v, want one ERROR line that names the operation", lines)
			}
		})
	}
}

// A typed handler that fails because its client closed the request writes no error line, and the
// request's line reads 499; under a key, whose answer is kept whoever waits for it, it is a fault
// like any other. Both are as writeHandlerError has them.
func TestATypedHandlersErrorAfterItsClientClosedIsLoggedAsItsWritersIs(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	key := createTestIssue(t, handler, "TEST", "Issue")
	// logged is what one write whose client closes it while its handler runs leaves in the log: its
	// error lines, and the status its own line reads.
	logged := func(t *testing.T, requestKey string, answer func(http.ResponseWriter, *http.Request, error)) (faults int, status any) {
		t.Helper()
		closed, closeClient := context.WithCancel(t.Context())
		defer closeClient()
		alone := servedWith(t, served, "POST /api/v1/issues/{key}/comments", "scratch.comment", func(w http.ResponseWriter, r *http.Request) {
			closeClient()
			answer(w, r, fmt.Errorf("read the store: %w", context.Canceled))
		})
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]string{"body": "hello"}, "alice").WithContext(closed)
		if requestKey != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
		}
		before := logs.Len()
		alone.ServeHTTP(httptest.NewRecorder(), request)
		for _, line := range logtest.JSONLines(t, logs.String()[before:]) {
			if line["msg"] == "dispatch: API handler failed" {
				faults++
			}
			if line["status"] != nil {
				status = line["status"]
			}
		}
		return faults, status
	}
	for _, test := range []struct {
		name, key string
		faults    int
		status    float64
	}{
		{"a write sent without a key", "", 0, accesslog.StatusClientClosed},
		{"a keyed write", "closed", 1, http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			for form, answer := range map[string]func(http.ResponseWriter, *http.Request, error){
				"writer": served.writeHandlerError,
				"typed": func(w http.ResponseWriter, r *http.Request, err error) {
					writeProblem(w, ProblemFor(r.Context(), "postApiV2Things", err))
				},
			} {
				requestKey := test.key
				if requestKey != "" {
					requestKey += "-" + form
				}
				if faults, status := logged(t, requestKey, answer); faults != test.faults || status != test.status {
					t.Errorf("the %s form logged %d error lines and the request's line reads %v, want %d and %v", form, faults, status, test.faults, test.status)
				}
			}
		})
	}
}

func handlerOnly(ctx context.Context, err error) (*routing.Problem, bool) {
	return handlerProblem(ctx, (&server{}).problemFacts(), "", false, err), true
}

func requireAnswered(t *testing.T, what string, status int, header http.Header, body []byte, wantStatus int, wantHeader http.Header, wantBody string) {
	t.Helper()
	if status != wantStatus || string(body) != wantBody {
		t.Errorf("%s answered %d %s, want %d %s", what, status, body, wantStatus, wantBody)
	}
	for name, values := range wantHeader {
		if got := header.Values(name); fmt.Sprint(got) != fmt.Sprint(values) {
			t.Errorf("%s answered %s %q, want %q", what, name, got, values)
		}
	}
}

// A refill another server met and stored reaches each read that judges the listener's roster on
// this server as the refill it was: 503 ENVOY_REFILLING with the listener's own Retry-After. The
// stored error is no *envoy.RefillingError, so each such read hands the writer one built from the
// stored Retry-After.
func TestARefillAnotherServerStoredAnswersRefilling(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	roster.refilling.Store(true)
	handler, _, served := cachedRouteStatusServer(t, roster)
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	other, _ := secondRouteStatusServer(t, served)
	key := routedIssueKey(t, handler, "role:sre")
	requireReach(t, handler, key, "unknown", "", "refilling")

	for _, target := range []string{"/api/v2/agents", "/api/v2/issues?route_status=live"} {
		requireEnvoyRefilling(t, dispatchRequest(t, other, http.MethodGet, target, nil, "alice"), "7")
	}
}
