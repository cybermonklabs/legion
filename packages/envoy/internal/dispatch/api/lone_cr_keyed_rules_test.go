package api

import (
	"maps"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestEveryKeyedInventoryRouteHasALoneCRRule(t *testing.T) {
	t.Parallel()
	inventory := readIdentifierInventory(t)
	mounted := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	for _, entry := range inventory.Entries {
		switch entry.Class {
		case classRefuses:
		case classCompat, classReads, classUnreadAtBase:
			continue
		default:
			t.Errorf("%s: class %q is one this test does not read", entry.named(), entry.Class)
			continue
		}
		if !entry.Keyed {
			continue
		}
		name := entry.Method + " " + entry.Pattern
		route, ok := mounted[name]
		if !ok {
			t.Errorf("%s: route is not mounted", entry.named())
			continue
		}
		if route.LoneCRs == nil {
			t.Errorf("%s: keyed refusal route has no LoneCRs pre-claim rule", entry.named())
		}
	}
}

func TestEveryLoneCRRuleNamesAMountedRoute(t *testing.T) {
	t.Parallel()
	registered := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if keyedMethod(route) {
			registered[route.Method+" "+route.Pattern] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(keyedLoneCRRules)) {
		if !registered[name] {
			t.Errorf("keyedLoneCRRules names %q, which is no mounted keyed route", name)
		}
	}
}

var sharedLoneCRRules = map[string]string{
	"api.loneCRActQueryRule": "it reads the acting session through requestSessionSent, which reads a route's decoded " +
		"query where the decoder reads it and the raw query only where it does not",
}

func loneCRRuleName(rule loneCRRule) string {
	name := runtime.FuncForPC(reflect.ValueOf(rule).Pointer()).Name()
	return name[strings.LastIndex(name, "/")+1:]
}

func loneCRRuleReaches(routes []apiRoute) []string {
	v1Only, shared := map[uintptr]string{}, map[uintptr]string{}
	for _, rule := range keyedLoneCRRules {
		name := loneCRRuleName(rule)
		if sharedLoneCRRules[name] == "" {
			v1Only[reflect.ValueOf(rule).Pointer()] = name
		} else {
			shared[reflect.ValueOf(rule).Pointer()] = name
		}
	}
	testHooks := map[string]bool{}
	for _, declaration := range routeRegistry {
		if declaration.TestHook {
			testHooks[declaration.Method+" "+testHookV2Pattern(declaration.Pattern)] = true
		}
	}
	var reaches []string
	for _, route := range routes {
		if route.Version == apiV1 || route.LoneCRs == nil {
			continue
		}
		name := route.Method + " " + route.Pattern
		rule := reflect.ValueOf(route.LoneCRs).Pointer()
		if v1Only[rule] != "" {
			reaches = append(reaches, name+" carries "+v1Only[rule]+", a rule of keyedLoneCRRules, which reads a "+
				"request as /api/v1 wrote it: give the route its own version's rule, or admit the rule in "+
				"sharedLoneCRRules with the reason it may")
		}
		if testHook := !route.columns && testHooks[name]; shared[rule] != "" && !route.decoded() && !testHook {
			reaches = append(reaches, name+" carries "+shared[rule]+", which sharedLoneCRRules admits only on a "+
				"route the decoder reads or a test hook, and the decoder does not read this route, so the rule "+
				"would read its raw query")
		}
	}
	return reaches
}

// TestAKeyedLoneCRRuleOfV1ReachesNoOtherVersion holds the rules of keyedLoneCRRules, which read a
// request as /api/v1 wrote it (loneCRV1UploadRule reads the raw query, which rawQueryReaders admits
// whatever handler reaches it), to the /api/v1 routes of the built table: a route of another
// version that carries one fails naming the route and the rule, unless sharedLoneCRRules admits the
// rule and the route is one the decoder reads or a test hook.
func TestAKeyedLoneCRRuleOfV1ReachesNoOtherVersion(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	for _, reach := range loneCRRuleReaches(routes) {
		t.Error(reach)
	}
	held := map[string]bool{}
	for _, rule := range keyedLoneCRRules {
		held[loneCRRuleName(rule)] = true
	}
	for _, name := range slices.Sorted(maps.Keys(sharedLoneCRRules)) {
		if !held[name] {
			t.Errorf("sharedLoneCRRules admits %s, which is no rule of keyedLoneCRRules: delete its line", name)
		}
	}
	mounted := func(t *testing.T, version apiVersion, method, pattern string) apiRoute {
		t.Helper()
		at := slices.IndexFunc(routes, func(route apiRoute) bool {
			return route.Version == version && route.Method == method && route.Pattern == pattern
		})
		if at < 0 {
			t.Fatalf("the table mounts no %s %s", method, pattern)
		}
		return routes[at]
	}

	t.Run("a v2 copy of a v1 upload route", func(t *testing.T) {
		copied := mounted(t, apiV1, http.MethodPost, "/api/v1/issues/{key}/artifacts")
		copied.Version = apiV2
		copied.Pattern = "/api/v2/issues/{key}/artifacts"
		got := loneCRRuleReaches(append(slices.Clone(routes), copied))
		if len(got) != 1 || !strings.HasPrefix(got[0], "POST /api/v2/issues/{key}/artifacts carries ") ||
			!strings.Contains(got[0], "loneCRV1UploadRule") {
			t.Errorf("with the v1 upload route copied to /api/v2, the guard names %q; want that copy named with "+
				"loneCRV1UploadRule", got)
		}
	})

	t.Run("an undecoded copy of a v2 row that carries the act query rule", func(t *testing.T) {
		copied := mounted(t, apiV2, http.MethodPost, "/api/v2/me/agent-tokens")
		if name := loneCRRuleName(copied.LoneCRs); name != "api.loneCRActQueryRule" || !copied.decoded() {
			t.Fatalf("POST /api/v2/me/agent-tokens carries %s and is decoded=%t; want api.loneCRActQueryRule on a decoded route",
				name, copied.decoded())
		}
		copied.OfINFRA979 = true
		got := loneCRRuleReaches(append(slices.Clone(routes), copied))
		if len(got) != 1 || !strings.HasPrefix(got[0], "POST /api/v2/me/agent-tokens carries api.loneCRActQueryRule, ") {
			t.Errorf("with POST /api/v2/me/agent-tokens undecoded, the guard names %q; want that route named with "+
				"loneCRActQueryRule", got)
		}
	})
}
