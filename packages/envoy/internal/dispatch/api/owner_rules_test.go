package api

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnUndeclaredOwnerRuleIsRefused: a handler reads as the tables' owner only under a rule that
// its route declares. Under another one it is refused before the read runs.
func TestAnUndeclaredOwnerRuleIsRefused(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	const rule store.OwnerRule = "a rule of this test"
	for _, row := range []struct {
		pattern string
		rules   []store.OwnerRule
		want    error
	}{
		{"/owner-rule-undeclared", nil, store.ErrOwnerRuleNotDeclared},
		{"/owner-rule-declared", []store.OwnerRule{rule}, nil},
	} {
		var ran bool
		var got error
		made := madeUpRow()
		made.Versions, made.Pattern, made.OwnerRules = onlyV2, row.pattern, row.rules
		made.Handler = func(w http.ResponseWriter, r *http.Request) {
			got = pgx.BeginFunc(r.Context(), served.deps.Store.Pool, func(tx pgx.Tx) error {
				return store.AsOwner(r.Context(), tx, rule, func(tx pgx.Tx) error {
					ran = true
					var role string
					if err := tx.QueryRow(r.Context(), `select current_user::text`).Scan(&role); err != nil || role == store.RequestRole {
						t.Errorf("the rule ran as %q, %v, want the tables' owner", role, err)
					}
					return nil
				})
			})
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		for _, route := range mountRow(made) {
			mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
		}
		if response := dispatchRequest(t, mux, http.MethodGet, "/api/v2"+row.pattern, nil, "alice"); response.Code != http.StatusNoContent {
			t.Fatalf("%s answered %d %s, want its handler's 204", row.pattern, response.Code, response.Body)
		}
		if !errors.Is(got, row.want) || ran != (row.want == nil) {
			t.Errorf("%s: the owner read answered %v and ran: %t, want %v", row.pattern, got, ran, row.want)
		}
	}
}
