package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var undeclaredRules struct {
	sync.Mutex
	refusals map[string]bool
}

type expectsUndeclaredRules struct{}

type expectedRefusal struct {
	rule  store.OwnerRule
	heard atomic.Int64
}

func recordUndeclaredRule(ctx context.Context, route string, rule store.OwnerRule) {
	if expected, _ := ctx.Value(expectsUndeclaredRules{}).(*expectedRefusal); expected != nil && expected.rule == rule {
		expected.heard.Add(1)
		return
	}
	if _, served := ctx.Value(mountKey{}).(*mount); !served {
		return
	}
	undeclaredRules.Lock()
	defer undeclaredRules.Unlock()
	if undeclaredRules.refusals == nil {
		undeclaredRules.refusals = map[string]bool{}
	}
	undeclaredRules.refusals[fmt.Sprintf("%s: %q", route, rule)] = true
}

// expectRuleRefusal marks the context of one call that a test makes to see rule refused, so the run's guard does not take it
// for a declaration that a route lacks. A refusal of any other rule under the context still counts, and the test fails
// where rule was not refused.
func expectRuleRefusal(t testing.TB, ctx context.Context, rule store.OwnerRule) context.Context {
	t.Helper()
	expected := &expectedRefusal{rule: rule}
	testcleanup.Add(t, func() {
		if expected.heard.Load() == 0 && !t.Failed() {
			t.Errorf("the owner rule %q was not refused where the test expects it", rule)
		}
	})
	return context.WithValue(ctx, expectsUndeclaredRules{}, expected)
}

// refusingRule serves each request of handler under expectRuleRefusal.
func refusingRule(t testing.TB, handler http.Handler, rule store.OwnerRule) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(expectRuleRefusal(t, r.Context(), rule)))
	})
}

func refusedUndeclaredRules() []string {
	undeclaredRules.Lock()
	defer undeclaredRules.Unlock()
	return slices.Sorted(maps.Keys(undeclaredRules.refusals))
}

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
		expected := &expectedRefusal{rule: rule}
		made := madeUpRow()
		made.Versions, made.Pattern, made.OwnerRules = onlyV2, row.pattern, row.rules
		made.Handler = func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), expectsUndeclaredRules{}, expected)
			got = pgx.BeginFunc(ctx, served.deps.Store.Pool, func(tx pgx.Tx) error {
				return store.AsOwner(ctx, tx, rule, func(tx pgx.Tx) error {
					ran = true
					var role string
					if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role == store.RequestRole {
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
		if refused := expected.heard.Load(); refused != 0 != (row.want != nil) {
			t.Errorf("%s: the run's guard heard of %d refusals, want one: %t", row.pattern, refused, row.want != nil)
		}
	}
}
