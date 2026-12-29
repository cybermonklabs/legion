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
					if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || store.IsRequestRole(role) {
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

func TestMergeReportOwnerReadDeclarationsStayOnTheirTwoRoutes(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{TestHooksEnabled: true}}
	routes := served.routes()
	if faults := mergeReportOwnerRuleFaults(routes); len(faults) != 0 {
		t.Fatalf("the mounted route table has invalid merge-report declarations: %q", faults)
	}
	var declared []string
	for _, route := range routes {
		if slices.Contains(route.OwnerRules, store.OwnerReadsMergeReports) {
			declared = append(declared, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(declared)
	if !slices.Equal(declared, []string{
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail",
		"GET /api/v2/merge-window/decisions",
	}) {
		t.Errorf("merge-report owner reads=%q, want the decisions and tail GET routes only", declared)
	}
	for _, row := range []struct {
		name    string
		refused bool
	}{
		{"GET /api/v2/merge-window/decisions", false},
		{"GET /api/v1/merge-window/repos/{owner}/{name}/tail", false},
		{"GET /api/v2/merge-bot/shadow", true},
		{"GET /api/v2/merge-bot/journal", true},
		{"GET /api/v2/issues", true},
		{"POST /api/v2/issues", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			index := slices.IndexFunc(routes, func(route apiRoute) bool { return route.Method+" "+route.Pattern == row.name })
			if index < 0 {
				t.Fatalf("the mounted route table has no %s", row.name)
			}
			made := routes[index]
			made.OwnerRules = append(slices.Clone(made.OwnerRules), store.OwnerReadsMergeReports)
			faults := mergeReportOwnerRuleFaults([]apiRoute{made})
			if !row.refused {
				if len(faults) != 0 {
					t.Fatalf("an approved merge-report declaration was refused: %q", faults)
				}
				return
			}
			want := row.name + ": declares the merge-report owner read, which only GET /api/v2/merge-window/decisions and GET /api/v1/merge-window/repos/{owner}/{name}/tail may declare"
			if !slices.Equal(faults, []string{want}) {
				t.Fatalf("declaration faults=%q, want %q", faults, []string{want})
			}
			func() {
				defer func() {
					got := recover()
					want := "api.Register: the route table declares the merge-report owner read where it may not stand: " + want
					if got != want {
						t.Errorf("mounting the unused third declaration panicked with %v, want %q", got, want)
					}
				}()
				(&server{}).mountRouteTable(http.NewServeMux(), []apiRoute{made})
			}()
			made.OwnerRules = slices.DeleteFunc(made.OwnerRules, func(rule store.OwnerRule) bool { return rule == store.OwnerReadsMergeReports })
			if faults := mergeReportOwnerRuleFaults([]apiRoute{made}); len(faults) != 0 {
				t.Fatalf("removing the merge-report rule still refused an existing route: %q", faults)
			}
		})
	}
	t.Run("refusals notify the existing observer once", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			route string
			rules []store.OwnerRule
			write bool
		}{
			{"GET /api/v2/merge-window/decisions", nil, false},
			{"GET /api/v2/merge-bot/shadow", []store.OwnerRule{store.OwnerReadsMergeReports}, false},
			{"GET /api/v1/merge-window/repos/{owner}/{name}/tail", []store.OwnerRule{store.OwnerReadsMergeReports}, true},
		} {
			expected := &expectedRefusal{rule: store.OwnerReadsMergeReports}
			ctx := context.WithValue(context.Background(), expectsUndeclaredRules{}, expected)
			ctx = store.WithOwnerRules(ctx, row.route, row.rules)
			var err error
			if row.write {
				err = store.AsOwner(ctx, nil, store.OwnerReadsMergeReports, func(pgx.Tx) error {
					t.Error("refused write-capable callback ran")
					return nil
				})
			} else {
				err = store.AsOwnerIn(ctx, nil, store.OwnerReadsMergeReports, func(store.Queryer) error {
					t.Error("refused owner-read callback ran")
					return nil
				})
			}
			if !errors.Is(err, store.ErrOwnerRuleNotDeclared) || expected.heard.Load() != 1 {
				t.Errorf("%s: refusal=%v, observer calls=%d; want ErrOwnerRuleNotDeclared and one call", row.route, err, expected.heard.Load())
			}
		}
	})
}
