package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var undeclaredRules struct {
	sync.Mutex
	refusals map[string]bool
}

type expectsUndeclaredRules struct{}

func recordUndeclaredRule(ctx context.Context, route string, rule store.OwnerRule) {
	if expected, _ := ctx.Value(expectsUndeclaredRules{}).(*atomic.Int64); expected != nil {
		expected.Add(1)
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

func refusedUndeclaredRules() []string {
	undeclaredRules.Lock()
	defer undeclaredRules.Unlock()
	return slices.Sorted(maps.Keys(undeclaredRules.refusals))
}

func TestAnUndeclaredOwnerRuleIsRefused(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	requests := storetest.Request(t, database).Pool
	const rule store.OwnerRule = "a rule of this test"
	for _, row := range []struct {
		pattern string
		rules   []store.OwnerRule
		want    error
	}{
		{"/owner-rule-undeclared", nil, store.ErrOwnerRuleNotDeclared},
		{"/owner-rule-declared", []store.OwnerRule{rule}, nil},
	} {
		var got error
		var heard atomic.Int64
		var roles []string
		made := madeUpRow()
		made.Versions, made.Pattern, made.OwnerRules = onlyV2, row.pattern, row.rules
		made.Handler = func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(store.WithViewer(r.Context(), store.Viewer{}), expectsUndeclaredRules{}, &heard)
			readRole := func(tx pgx.Tx) error {
				var role string
				err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role)
				roles = append(roles, role)
				return err
			}
			got = pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error {
				if err := readRole(tx); err != nil {
					return err
				}
				if err := store.AsOwner(ctx, tx, rule, readRole); err != nil {
					return err
				}
				return readRole(tx)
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
		if !errors.Is(got, row.want) {
			t.Errorf("%s: the owner read answered %v, want %v", row.pattern, got, row.want)
		}
		if refused := heard.Load(); refused != 0 != (row.want != nil) {
			t.Errorf("%s: the run's guard heard of %d refusals, want one: %t", row.pattern, refused, row.want != nil)
		}
		switch {
		case len(roles) == 0 || roles[0] != store.RequestRole:
			t.Errorf("%s: the transaction began as %v, want %s", row.pattern, roles, store.RequestRole)
		case row.want != nil && len(roles) != 1:
			t.Errorf("%s: the refused rule ran as %v", row.pattern, roles[1:])
		case row.want == nil && (len(roles) != 3 || roles[1] == store.RequestRole || roles[2] != store.RequestRole):
			t.Errorf("%s: the transaction ran as %v, want the tables' owner for the rule alone", row.pattern, roles)
		}
	}
}

func TestAModuleDefaultSetsNoOwnerRules(t *testing.T) {
	t.Parallel()
	registries := withRouteRegistry(packageRegistries().declarations())
	registries.v1Legacy.defaults = Policy{OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree}}
	const want = "module v1legacy: its default policy sets OwnerRules, which only a route's own declaration states"
	if refusal := registerRefusalOf(t, registries); !strings.Contains(refusal, want) {
		t.Errorf("Register refused a default that sets OwnerRules with %q, want %q", refusal, want)
	}
}
