//go:build e2e && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/app"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

const unreadableOuterSightEnv = "UNREADABLE_ROWS_OUTER_SIGHT"

const unreadableOuterSightOutEnv = "UNREADABLE_ROWS_OUTER_SIGHT_OUT"

var unreadableDeployedRoutes = sync.OnceValues(func() (map[string]core.ApiRoute, error) {
	composed, faults := app.Compose(app.Modules(), core.Deps{})
	if len(faults) > 0 {
		return nil, fmt.Errorf("the composed routes cannot be served: %s", strings.Join(faults, "; "))
	}
	routes := make(map[string]core.ApiRoute, len(composed))
	for _, route := range composed {
		routes[route.Key()] = route.Route.Route
	}
	return routes, nil
})

func unreadableOuterSight(t *testing.T, route unreadableRoute, caller unreadableCaller) bool {
	t.Helper()
	outer, _ := unreadableOuterSightOf(t, route, caller)
	return outer
}

func unreadableOuterSightOf(t *testing.T, route unreadableRoute, caller unreadableCaller) (bool, string) {
	t.Helper()
	if unreadableOuterSightBypassed(t) {
		return false, "this build's writes skip the outer sight hold"
	}
	deployed := unreadableDeployedRoute(t, route)
	held := unreadableHiddenTarget(deployed)
	switch {
	case deployed.Method == http.MethodGet:
		return false, "a read"
	case caller.approveOnly && !route.approve:
		return false, "the limited-token gate answers an approve-only token off the routes it may call, before the hold"
	case caller.delegated && !route.delegation:
		return false, "the limited-token gate answers a delegation off the routes the delegation policy admits, before the hold"
	case deployed.Sight != routing.SightPath:
		return false, "classed " + deployed.Sight.String() + ", not " + routing.SightPath.String()
	case slices.Contains([]routing.CallerKind{routing.CallerAccessAccount, routing.CallerReportSession, routing.CallerReportDaemon}, deployed.Caller.Kind):
		t.Fatalf("%s refuses a browser sign-in late: the hold hands one on there, and the proof names no caller a sign-in", route.name())
	case held != "":
		return false, "the hidden-target check holds " + held
	case (caller.scoped || caller.delegated) && deployed.Scope == routing.ScopeProject:
		return false, "a token naming one project is handed on to the project gate (scope " + string(deployed.Scope) + ")"
	}
	why := "sightPath, scope " + string(deployed.Scope) + ", no hidden-target check, and no gate before the hold answers this caller"
	if deployed.AdminsReach || deployed.AccessAccountsReach {
		why += "; the hold hands on administrators and access accounts, and the caller is neither"
	}
	return true, why
}

func unreadableHiddenTarget(route core.ApiRoute) string {
	switch {
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return "an issue's comment create"
	case route.IDs != nil && route.IDs.Kind == "ask", strings.Contains(route.Pattern, "/me/threads/{id}"):
		return "an ask's route"
	case strings.Contains(route.Pattern, "/marks/{kind}/{id}"):
		return "a marked ask's route"
	}
	return ""
}

func unreadableOuterSightBypassed(t *testing.T) bool {
	t.Helper()
	switch value := os.Getenv(unreadableOuterSightEnv); value {
	case "":
		return false
	case "bypassed":
		return true
	default:
		t.Fatalf("%s is %q: unset, or bypassed for the scratch build", unreadableOuterSightEnv, value)
		return false
	}
}

func unreadableDeployedRoute(t *testing.T, route unreadableRoute) core.ApiRoute {
	t.Helper()
	routes, err := unreadableDeployedRoutes()
	if err != nil {
		t.Fatal(err)
	}
	deployed, ok := routes[route.method+" "+route.pattern]
	if !ok {
		t.Fatalf("a deployed server serves no %s %s", route.method, route.pattern)
	}
	return deployed
}

type unreadableRouteVariant struct {
	arm, rowKind string
}

func unreadableRequiredRouteInventory(askKinds []string) (map[string][]unreadableRouteVariant, error) {
	routes, err := unreadableDeployedRoutes()
	if err != nil {
		return nil, err
	}
	design := []string{
		"PATCH /api/v1/comments/{id}",
		"DELETE /api/v1/comments/{id}",
		"POST /api/v1/comments/{id}/resolve",
		"POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject",
		"POST /api/v1/comments/{id}/reopen",
		"PATCH /api/v1/messages/{id}",
		"DELETE /api/v1/messages/{id}",
		"POST /api/v1/results/{id}/retract",
		"PATCH /api/v1/asks/{id}",
		"POST /api/v1/asks/{id}/resolve",
		"POST /api/v1/asks/{id}/answer",
		"POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/asks/{id}/asked-of",
	}
	required := map[string][]string{
		"PUT /api/v2/comments/{id}/body": nil,
	}
	for _, name := range design {
		route, ok := routes[name]
		if !ok {
			return nil, fmt.Errorf("Design route %s is not served", name)
		}
		successor, err := unreadableSuccessor(route)
		if err != nil {
			return nil, fmt.Errorf("Design route %s: %w", name, err)
		}
		required[name] = nil
		required[successor] = nil
	}
	inventory := make(map[string][]unreadableRouteVariant, len(required))
	for name := range required {
		route, ok := routes[name]
		if !ok {
			return nil, fmt.Errorf("required unreadable-row route %s is not served", name)
		}
		switch {
		case name == "POST /api/v1/asks/{id}/resolve":
			required[name] = []string{"resolved", "retracted"}
		case route.Version == core.ApiV1:
			required[name] = []string{""}
		default:
			if required[name], err = unreadableBodyArms(route.Body); err != nil {
				return nil, fmt.Errorf("required unreadable-row route %s: %w", name, err)
			}
			if name == "PATCH /api/v2/asks/{id}" && route.Body.Kind == routing.BodyJSON {
				required[name] = []string{"question", "asked_of"}
			}
		}
		var kinds []string
		switch {
		case strings.Contains(route.Pattern, "/comments/"):
			kinds = []string{"comment"}
		case strings.Contains(route.Pattern, "/messages/"):
			kinds = []string{"message"}
		case strings.Contains(route.Pattern, "/results/"):
			kinds = []string{"result"}
		case strings.Contains(route.Pattern, "/asks/"):
			kinds = askKinds
		default:
			return nil, fmt.Errorf("required unreadable-row route %s has no row kind", name)
		}
		for _, arm := range required[name] {
			for _, kind := range kinds {
				inventory[name] = append(inventory[name], unreadableRouteVariant{arm: arm, rowKind: kind})
			}
		}
	}
	return inventory, nil
}

func unreadableCheckRouteInventory(actual, required map[string][]unreadableRouteVariant) error {
	var differences []string
	for name, variants := range required {
		selected, ok := actual[name]
		if !ok {
			differences = append(differences, "missing required route "+name)
			continue
		}
		if len(selected) == 0 {
			differences = append(differences, "empty body-arm/row-kind selection for "+name)
			continue
		}
		distinct := map[unreadableRouteVariant]bool{}
		for _, variant := range selected {
			distinct[variant] = true
		}
		for _, variant := range variants {
			if !distinct[variant] {
				differences = append(differences, fmt.Sprintf("missing body arm %q row kind %q for %s", variant.arm, variant.rowKind, name))
			}
		}
		for variant := range distinct {
			if !slices.Contains(variants, variant) {
				differences = append(differences, fmt.Sprintf("unexpected body arm %q row kind %q for %s", variant.arm, variant.rowKind, name))
			}
		}
	}
	for name := range actual {
		if _, ok := required[name]; !ok {
			differences = append(differences, "unexpected route "+name)
		}
	}
	slices.Sort(differences)
	if len(differences) > 0 {
		return errors.New(strings.Join(differences, "\n"))
	}
	return nil
}

func unreadableSuccessor(route core.ApiRoute) (string, error) {
	next := route.Successor
	if !reflect.DeepEqual(next, core.Successor{Method: next.Method, Pattern: next.Pattern}) || !strings.HasPrefix(next.Pattern, "/") ||
		!slices.Contains([]string{http.MethodPatch, http.MethodDelete, http.MethodPost, http.MethodPut}, next.Method) {
		return "", fmt.Errorf("its successor is %+v, want one write route with no binding", next)
	}
	return next.Method + " " + core.VersionPrefix(core.ApiV2) + next.Pattern, nil
}

func unreadableBodyArms(body routing.RequestBody) ([]string, error) {
	arms := slices.Sorted(maps.Keys(body.Arms))
	switch {
	case body.Kind == routing.BodyJSON && len(arms) == 0:
		return []string{""}, nil
	case body.Kind == routing.BodyStateUnion && len(arms) > 0 && arms[0] != "":
		return arms, nil
	}
	return nil, fmt.Errorf("its body is of kind %d with the arms %q, want a JSON body with none or a state union with named ones", body.Kind, arms)
}

func (p *unreadableProof) unreadableKeyRows(t *testing.T, keys ...string) string {
	t.Helper()
	var named []string
	for _, key := range keys {
		if key != "" {
			named = append(named, key, strconv.Quote(key))
		}
	}
	if len(named) == 0 {
		return ""
	}
	conn, err := pgx.Connect(t.Context(), p.server.process.databaseURL)
	if err != nil {
		t.Fatalf("connect to the process's database to read the keys %q: %v", keys, err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(t.Context(), `select row_to_json(k)::text from request_keys k
		where idempotency_key = any($1) order by idempotency_key, login`, named)
	if err != nil {
		t.Fatalf("read the keys %q: %v", keys, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys %q: %v", keys, err)
	}
	return strings.Join(lines, "\n")
}

func (p *unreadableProof) requireUnreadableOuterRefusal(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, missing, unseen serviceDescReply, before string, keys ...string) {
	t.Helper()
	for _, answer := range []serviceDescReply{missing, unseen} {
		if key, replayed := answer.header.Get("Idempotency-Key"), answer.header.Get("Idempotency-Replayed"); key != "" || replayed != "" {
			t.Errorf("%s as the %s with %s: %s, which the outer sight hold answers, answered Idempotency-Key %q and Idempotency-Replayed %q, want neither",
				route.name(), caller.name, sent, answer.request, key, replayed)
		}
	}
	if after := p.unreadableKeyRows(t, keys...); after != before {
		t.Errorf("%s as the %s with %s: the outer sight hold answers both requests, and the keys %q changed:\nbefore %s\nafter %s",
			route.name(), caller.name, sent, keys, before, after)
	}
}

func requireUnreadableEchoes(t *testing.T, route unreadableRoute, caller unreadableCaller, sent string, answer serviceDescReply, key string) {
	t.Helper()
	if key == "" || !route.keepsKeys() {
		return
	}
	if got := answer.header.Get("Idempotency-Key"); got != key && got != strconv.Quote(key) {
		t.Errorf("%s as the %s with %s: %s answered Idempotency-Key %q, want the key it sent, %q: it did not reach the keyed layer",
			route.name(), caller.name, sent, answer.request, got, key)
	}
}

func unreadableOuterSightList(t *testing.T, routes []unreadableRoute, callers ...unreadableCaller) string {
	t.Helper()
	var lines []string
	declared := map[string]bool{}
	for _, route := range routes {
		name := route.method + " " + route.pattern
		if !declared[name] {
			declared[name] = true
			d := unreadableDeployedRoute(t, route)
			lines = append(lines, "declaration\t"+name+"\tsight="+d.Sight.String()+"\tscope="+string(d.Scope)+"\tcaller="+core.CallerKindFactsOf(d.Caller.Kind).Name+
				"\thidden-target="+strconv.FormatBool(unreadableHiddenTarget(d) != "")+
				"\tadmins-reach="+strconv.FormatBool(d.AdminsReach)+"\taccess-accounts-reach="+strconv.FormatBool(d.AccessAccountsReach))
		}
		for _, caller := range callers {
			outer, why := unreadableOuterSightOf(t, route, caller)
			kind := "not outer sight"
			if outer {
				kind = "outer sight"
			}
			lines = append(lines, kind+"\t"+name+"\t"+caller.name+"\t"+why)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}
