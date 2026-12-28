package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// publicState is a state of the policies' switch, and the role that a request works as in it while every project is
// public and nobody is limited.
type publicState struct {
	name, role string
	enter      func(t *testing.T, database *store.Store)
}

var (
	// policiesOff is how a deployment gets a release. One limited member or one private project gives each request the
	// other state's role.
	policiesOff = publicState{name: "policies-off", role: store.RequestRole, enter: func(*testing.T, *store.Store) {}}
	policiesOn  = publicState{name: "policies-on", role: store.RequestRole, enter: func(*testing.T, *store.Store) {}}
)

// silentRoute is a route that sends no statement as the request. Where it reads the tables, it reads them as their owner
// under rule, in a statement that asks finds. Where rule is empty no table answers it, and answeredBy says what does.
type silentRoute struct {
	answeredBy string
	rule       store.OwnerRule
	asks       *regexp.Regexp
}

const (
	answeredByCredential = "the credential that the request resolved, from memory"
	answeredByGitHub     = "GitHub, asked for the App's installation at each call"
)

var deliverySettingsAlone = silentRoute{
	answeredBy: "the one row of delivery_settings, which holds no project",
	rule:       delivery.OwnerReadsDeliverySettings,
	asks:       regexp.MustCompile(`(?i)\bfrom\s+delivery_settings\b`),
}

var silentRoutes = map[string]silentRoute{
	"GET /api/v1/credential-requests":                          {answeredBy: noBroker},
	"GET /api/v1/github/app-installation/{owner}/{repo}":       {answeredBy: answeredByGitHub},
	"GET /api/v1/settings/delivery":                            deliverySettingsAlone,
	"GET /api/v1/whoami":                                       {answeredBy: answeredByCredential},
	"GET /api/v2/me":                                           {answeredBy: answeredByCredential},
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {answeredBy: answeredByGitHub},
	"GET /api/v2/settings/delivery":                            deliverySettingsAlone,
}

// newPairWithBackends is a pair whose servers also have a pod reader and a conflict worker. Without them GET /agents/pods and
// GET /repositories/{owner}/{repo}/forward-merge answer before they ask what their caller sees. The worker knows no
// repository, which the caller's checks come before.
func newPairWithBackends(t *testing.T, world *driveWorld) allPublicPair {
	t.Helper()
	worker := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, worker.Close)
	deps := world.rig.deps
	deps.PodView = agentPodDemandReader(t, world)
	deps.ConflictWorker = conflicts.NewClient(worker.URL, nil)
	return newAllPublicPairOn(t, deps, world.raw)
}

// requestRoles reads the role of each statement and transaction of one request. Those that run as the tables' owner, under
// a rule that its route declares, stand apart.
type requestRoles struct {
	mu          sync.Mutex
	read, owned []store.RequestViewerStateForTest
}

func (r *requestRoles) of(request *http.Request) *http.Request {
	return request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if state.Owner {
			r.owned = append(r.owned, state)
			return
		}
		r.read = append(r.read, state)
	}))
}

// fault says what keeps the request, which route answered with status, from proving that it works as want. A refused
// request may have asked nothing.
func (r *requestRoles) fault(route apiRoute, status int, want string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := route.Method + " " + route.Pattern
	for _, state := range r.read {
		if state.Role != want {
			return fmt.Sprintf("%s works as %s, want %s: %s", name, state.Role, want, state.SQL)
		}
	}
	listing, listed := silentRoutes[name]
	switch silent := len(r.read) == 0; {
	case listed && !silent:
		return fmt.Sprintf("%s asked the database %q as a request, and silentRoutes says that %s answers it", name, r.read[0].SQL, listing.answeredBy)
	case listed:
		return listing.fault(name, route.OwnerRules, r.owned)
	case silent && route.Sight != sightDeployment && status < http.StatusBadRequest:
		return fmt.Sprintf("%s answered %d and asked the database nothing as a request, so its role is not proved", name, status)
	}
	return ""
}

// fault says how a listed route reads the tables otherwise than its entry says. The store refuses a read as the owner under
// a rule that the route does not declare, so a route that declares none reads no table.
func (s silentRoute) fault(name string, declared []store.OwnerRule, owned []store.RequestViewerStateForTest) string {
	for _, rule := range declared {
		// Every request resolves what its caller sees.
		if rule != s.rule && rule != store.OwnerReadsAccess {
			return fmt.Sprintf("%s declares the owner rule %q, and its entry in silentRoutes names %q", name, rule, s.rule)
		}
	}
	if s.rule == "" {
		return ""
	}
	if !slices.Contains(declared, s.rule) {
		return fmt.Sprintf("%s does not declare the owner rule %q that its entry in silentRoutes names", name, s.rule)
	}
	if !slices.ContainsFunc(owned, func(state store.RequestViewerStateForTest) bool { return s.asks.MatchString(state.SQL) }) {
		return fmt.Sprintf("%s sent no statement with %s as the tables' owner, among %d", name, s.asks, len(owned))
	}
	return ""
}

// requestRoleControls gives one request each role that the database can give it, and wants the check of every other role
// to fail.
func requestRoleControls(t *testing.T) {
	if policiesOff.role == policiesOn.role {
		t.Skip("today every request has one role")
	}
	database := storetest.Open(t)
	served := newRLSServer(t, database, true, testServerOptions{})
	createTestProject(t, served.handler, "PUBLIC")
	served.awaitWork(t)
	route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/projects", Sight: sightFiltered}}
	requireRole := func(when, want, other string) {
		t.Helper()
		roles := &requestRoles{}
		answer := served.serve(t, roles.of(newDispatchRequest(t, route.Method, route.Pattern, nil, "alice")))
		served.awaitWork(t)
		if fault := roles.fault(route, answer.Code, want); answer.Code != http.StatusOK || fault != "" {
			t.Errorf("%s the request answers %d: %s", when, answer.Code, fault)
		}
		if roles.fault(route, answer.Code, other) == "" {
			t.Errorf("%s the request passes for one that works as %s", when, other)
		}
	}
	policiesOff.enter(t, database)
	requireRole("with the policies off", policiesOff.role, policiesOn.role)
	seedExec(t, database, "one limited member", `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`)
	requireRole("with one limited member", policiesOn.role, policiesOff.role)
	seedExec(t, database, "nobody limited", `delete from people where email = 'limited@example.com'`)
	requireRole("with nobody limited again", policiesOff.role, policiesOn.role)
	policiesOn.enter(t, database)
	requireRole("with the policies on", policiesOn.role, policiesOff.role)

	if (&requestRoles{}).fault(route, http.StatusOK, policiesOn.role) == "" {
		t.Error("a request that asked nothing passes for one whose role is proved")
	}
	if fault := (&requestRoles{}).fault(route, http.StatusForbidden, policiesOn.role); fault != "" {
		t.Errorf("a refused request that asked nothing has the fault %q", fault)
	}
}

func silentRouteControls(t *testing.T) {
	asked := func(sql string) []store.RequestViewerStateForTest {
		return []store.RequestViewerStateForTest{{SQL: sql, Role: policiesOn.role}}
	}
	settings := "select value from delivery_settings"
	rules := []store.OwnerRule{delivery.OwnerReadsDeliverySettings}
	for _, test := range []struct {
		name, pattern string
		rules         []store.OwnerRule
		roles         *requestRoles
		holds         bool
	}{
		{"a listed route that asks as the owner", "/api/v2/settings/delivery", rules, &requestRoles{owned: asked(settings)}, true},
		{"a listed route that asks as the request", "/api/v2/settings/delivery", rules, &requestRoles{read: asked(settings)}, false},
		{"a listed route that does not ask what its entry says", "/api/v2/settings/delivery", rules, &requestRoles{owned: asked("select 1")}, false},
		{"a listed route that lost its rule", "/api/v2/settings/delivery", nil, &requestRoles{owned: asked(settings)}, false},
		{"a route of memory", "/api/v2/me", []store.OwnerRule{store.OwnerReadsAccess}, &requestRoles{}, true},
		{"a route of memory that may read as the owner", "/api/v2/me", rules, &requestRoles{}, false},
		{"a route of memory that asks as the request", "/api/v2/me", nil, &requestRoles{read: asked("select 1")}, false},
	} {
		route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: test.pattern, Sight: sightOwn, OwnerRules: test.rules}}
		if fault := test.roles.fault(route, http.StatusOK, policiesOn.role); (fault == "") != test.holds {
			t.Errorf("%s has the fault %q, want one: %t", test.name, fault, !test.holds)
		}
	}
}
