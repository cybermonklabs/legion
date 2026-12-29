package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A role-holder lookup that the Envoy listener fails is refused 503 ENVOY_UNAVAILABLE in
// Dispatch's own words on /api/v1 and /api/v2. The listener's reason, which holds whatever the
// listener echoed, reaches neither the answer nor the API's log, and the log records the code, the
// operation and the error's fields. Each lookup is held: the holder of a role and the successors of
// a session that a reply names (lookUpRoleHolderReply), and the holder of a role that a kept
// delivery names (keptRoleHolder).
//
//nolint:paralleltest // it swaps the default logger (captureServerLog, logtest.SetDefault).
func TestAListenerFailureOfARoleHolderLookupNamesNoneOfItsWords(t *testing.T) {
	const canary = "ghs_" + "canaryOfTheListenersFailure"
	var asked atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `{"error":%q}`, canary)
	}))
	t.Cleanup(listener.Close)
	logged := captureServerLog(t)
	s := directServer(Deps{Envoy: dispatchenvoy.New(listener.URL, dispatchenvoy.WithLogger(slog.New(slog.DiscardHandler)))})
	actor := model.Actor{Kind: "session", ID: "session-replier"}
	replaced := "session-replaced"
	lookups := []struct {
		name   string
		lookup func(ctx context.Context) error
	}{
		{"the holder of a role a reply names", func(ctx context.Context) error {
			_, err := s.lookUpRoleHolderReply(ctx, "role:planner", nil, actor, "")
			return err
		}},
		{"the successors of a session a reply names", func(ctx context.Context) error {
			_, err := s.lookUpRoleHolderReply(ctx, "session:"+replaced, &replaced, actor, "")
			return err
		}},
		{"the holder of a role a kept delivery names", func(ctx context.Context) error {
			_, err := s.keptRoleHolder(ctx, "role:planner")
			return err
		}},
	}
	for _, pattern := range []string{"/api/v1/messages/{id}", "/api/v2/messages/{id}"} {
		var route apiRoute
		for _, mounted := range readOnlyTable() {
			if mounted.Method == http.MethodGet && mounted.Pattern == pattern {
				route = mounted
			}
		}
		if route.Pattern == "" {
			t.Fatalf("the route table holds no GET %s", pattern)
		}
		wantType := route.refusalForm().ContentType()
		for _, lookup := range lookups {
			t.Run(lookup.name+" on "+pattern, func(t *testing.T) {
				before, from := asked.Load(), len(logged.String())
				response := httptest.NewRecorder()
				withMountedRoute(route, loneCRWarner{}, func(w http.ResponseWriter, r *http.Request) {
					s.writeHandlerError(w, r, lookup.lookup(r.Context()))
				})(response, httptest.NewRequest(http.MethodGet, strings.Replace(pattern, "{id}", uuid.NewString(), 1), nil))
				if asked.Load() == before {
					t.Fatal("the lookup never asked the listener, so this held nothing")
				}
				code, _ := refusalOf(t, response)
				if response.Code != http.StatusServiceUnavailable || code != apicode.EnvoyUnavailable.Name() ||
					response.Header().Get("Content-Type") != wantType {
					t.Errorf("answered %d %s under %q, want 503 %s under %s", response.Code, response.Body.String(),
						response.Header().Get("Content-Type"), apicode.EnvoyUnavailable.Name(), wantType)
				}
				if strings.Contains(response.Body.String(), canary) {
					t.Errorf("the refusal names the listener's words: %s", response.Body.String())
				}
				logs := logged.String()[from:]
				if strings.Contains(logs, canary) {
					t.Errorf("the API's log names the listener's words: %s", logs)
				}
				for _, field := range []string{"code=" + apicode.EnvoyUnavailable.Name(), fmt.Sprintf("operation=%q", "GET "+pattern)} {
					if !strings.Contains(logs, field) {
						t.Errorf("the API's log lacks %s: %s", field, logs)
					}
				}
			})
		}
	}
}
