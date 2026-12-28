package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
