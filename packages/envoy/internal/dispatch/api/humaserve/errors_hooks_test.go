//go:build testhooks

package humaserve_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type codeRecorder struct {
	http.ResponseWriter
	code       apicode.Code
	callStatus int
}

func (w *codeRecorder) RecordRefusalCode(code apicode.Code, callStatus int) {
	w.code, w.callStatus = code, callStatus
}

// TestARefusalOfAModuleIsRecordedAsTheServersOwn refuses with one code in each way that a module can,
// on a route whose policy does not declare the code. Each way hands the code to the layer that
// records it, and is held to the route's policy.
func TestARefusalOfAModuleIsRecordedAsTheServersOwn(t *testing.T) {
	t.Parallel()
	server := &core.Server{Deps: core.Deps{Logger: slog.New(slog.DiscardHandler)}}
	whole := routing.NewProblem(http.StatusConflict, apicode.IssueClaimed.Name(), "taken", refusalform.ErrorBody{Code: apicode.IssueClaimed.Name(), Error: "taken"}, nil)
	typed := apicode.Refuse(apicode.IssueClaimed, "taken")
	for why, serve := range map[string]func(layers layersOf) http.Handler{
		"a typed handler's code": func(layers layersOf) http.Handler {
			return mount(t, server, layers, typedThings(func() error { return typed }))
		},
		"a typed handler's whole refusal": func(layers layersOf) http.Handler {
			return mount(t, server, layers, typedThings(func() error { return whole }))
		},
		"a generated handler's whole refusal": func(layers layersOf) http.Handler {
			return mount(t, server, layers, generatedThings(func(w http.ResponseWriter, r *http.Request) { routing.WriteError(w, r, whole) }))
		},
		"a check before the handler": func(layers layersOf) http.Handler {
			return layers(routing.OperationFacts{Huma: huma.Operation{Method: http.MethodGet, Path: "/api/v2/things"}},
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if humaserve.Authorize(server, w, r, func(context.Context, *routing.Request) error { return whole }) {
						t.Error("the request goes on past the check that refused it")
					}
				}))
		},
	} {
		var violations []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{Route: "GET /things", Hooks: apirefusal.PolicyHooks{Report: func(violation apirefusal.Violation) { violations = append(violations, violation) }}}
		var recorder *codeRecorder
		answer := httptest.NewRecorder()
		serve(func(facts routing.OperationFacts, next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder = &codeRecorder{ResponseWriter: w}
				ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(r.Context(), policy))
				versioned(facts, next).ServeHTTP(recorder, r.WithContext(ctx))
			})
		}).ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/api/v2/things", nil))
		if want := `{"code":"` + apicode.IssueClaimed.Name() + `","error":"taken"}` + "\n"; answer.Code != http.StatusConflict || answer.Body.String() != want {
			t.Errorf("%s answered %d %q, want 409 %q", why, answer.Code, answer.Body, want)
		}
		if recorder.code != apicode.IssueClaimed || recorder.callStatus != 0 {
			t.Errorf("%s was recorded as %v with the call's status %d, want %v with none", why, recorder.code, recorder.callStatus, apicode.IssueClaimed)
		}
		if len(violations) != 1 || violations[0].Code != apicode.IssueClaimed || violations[0].Scope != apirefusal.ScopeHandler {
			t.Errorf("%s was reported as %+v, want one write of an undeclared code by the handler", why, violations)
		}
	}
}
