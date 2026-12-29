package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func TestOwnRefusalMarksOnlyProblemFormAndBrokerRoutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		form   RefusalForm
		broker bool
		marked bool
	}{
		{"plain-v2", RefusalPlain, false, false},
		{"problem-v2", RefusalProblem, false, true},
		{"plain-broker-v2", RefusalPlain, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			pattern := "/api/v2/marker-" + row.name
			route := v1Route(served, keyedRigRoute(pattern))
			route.Version, route.RefusalForm = apiV2, row.form
			if row.broker {
				route.Refusals = []apicode.Refusal{brokerUnconfiguredRefusal}
				route.Replay = served.brokerReplay([]apicode.Code{apicode.InvalidBody}, nil)
			}
			mux := http.NewServeMux()
			mux.HandleFunc(http.MethodPost+" "+pattern, routeContext(withMount(&mount{version: apiV2, route: &route},
				served.gateCallerScopes(route, served.keyedWrites(route, func(w http.ResponseWriter, r *http.Request) {
					writeError(w, r, apicode.InvalidBody, "the marker probe refuses this body")
				})))))
			first := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
			if first.Code != http.StatusBadRequest {
				t.Fatalf("first answer = %d %s, want 400", first.Code, first.Body)
			}
			var marked bool
			if err := database.Pool.QueryRow(t.Context(), `select headers::jsonb ? $3 from request_keys where login = $1 and idempotency_key = $2`,
				"alice", row.name, storedOwnRefusal).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if marked != row.marked {
				t.Errorf("stored own-refusal marker = %t, want %t", marked, row.marked)
			}
			repeat := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
			if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") || !replayed(repeat) {
				t.Fatalf("repeat = %d %s, want the first answer %d %s", repeat.Code, repeat.Body, first.Code, first.Body)
			}
			if _, disclosed := repeat.Header()[storedOwnRefusal]; disclosed {
				t.Error("the private marker reached the replay's response headers")
			}
			if row.form == RefusalPlain && !row.broker {
				route.RefusalForm = RefusalProblem
				converted := keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
				if converted.Code != first.Code || converted.Header().Get("Content-Type") != apirefusal.ProblemContentType {
					t.Fatalf("a later problem-form route replayed %d %s %s, want the earlier refusal converted to a problem", converted.Code, converted.Header().Get("Content-Type"), converted.Body)
				}
			}
		})
	}
}
