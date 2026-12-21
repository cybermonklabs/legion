package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	introspectionDocument = "GET /api/v2/openapi"
	introspectionCheck    = "POST /api/v2/me/capability-checks"
	introspectionRead     = "GET /api/v2/me/invocations/{id}"
)

func TestCallerIntrospectionAdmissionAndInventory(t *testing.T) {
	t.Parallel()
	table := readOnlyTable()
	read := futureIntrospectionRead()
	check := introspectionRoute(t, table, introspectionCheck)

	t.Run("mounted", func(t *testing.T) {
		for _, problem := range introspectionInventoryProblems(table) {
			t.Error(problem)
		}
	})

	t.Run("fourth-route", func(t *testing.T) {
		getIssues := introspectionRoute(t, table, "GET /api/v2/issues")
		postIssues := introspectionRoute(t, table, "POST /api/v2/issues")
		deletion := mountRow(routeRow{Method: http.MethodDelete, Pattern: "/openapi", Versions: onlyV2})[0]
		bothVersions := read.routeRow
		bothVersions.Versions = 0
		bothVersions.Pattern = strings.TrimPrefix(bothVersions.Pattern, "/api/v2")
		credentialRoute := check
		credentialRoute.CreatesCredential = true
		credentialStates := check
		credentialStates.CreatesCredentialStates = []string{"approved"}
		for _, route := range []apiRoute{getIssues, postIssues, deletion, mountRow(bothVersions)[0], credentialRoute, credentialStates} {
			route.CallerIntrospection = true
			name := route.Method + " " + route.Pattern
			faults := readClassRefusals([]apiRoute{route})
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, name+":") }) {
				t.Errorf("%s: marked row with credential creation=%t or states=%v: wanted a route refusal, got %v", name, route.CreatesCredential, route.CreatesCredentialStates, faults)
			}
		}
	})

	t.Run("future-routes", func(t *testing.T) {
		if faults := readClassRefusals([]apiRoute{read}); len(faults) != 0 {
			t.Fatalf("the future invocation read was refused: %v", faults)
		}
		post := check
		post.Read = readNoHistory
		if faults := readClassRefusals([]apiRoute{post}); len(faults) != 1 || !strings.HasPrefix(faults[0], introspectionCheck+":") {
			t.Errorf("a marked POST stating a read class must be refused by name, got %v", faults)
		}
	})

	t.Run("admission", func(t *testing.T) {
		driveCallerIntrospectionAdmission(t, []apiRoute{introspectionRoute(t, table, introspectionDocument), check, read})
	})

	t.Run("mark-removed", func(t *testing.T) {
		unmarked := slices.Clone(table)
		at := slices.IndexFunc(unmarked, func(route apiRoute) bool { return route.Method+" "+route.Pattern == introspectionDocument })
		if at < 0 {
			t.Fatalf("%s is not mounted", introspectionDocument)
		}
		unmarked[at].CallerIntrospection = false
		if problems := introspectionInventoryProblems(unmarked); !slices.Contains(problems, introspectionDocument+" is mounted without CallerIntrospection") {
			t.Errorf("the inventory must name the unmarked document route, got %v", problems)
		}
		if faults := readClassRefusals(unmarked); len(faults) != 0 {
			t.Errorf("the table without the mark must still mount: %v", faults)
		}
		rig := newBrokerTokenRig(t)
		caller := newBrokerCaller(t)
		cut := asof.CutAt(databaseClock(t, rig.database).Add(-time.Hour))
		ran := 0
		route := unmarked[at]
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		handler := rig.served.routeHandler(route)
		for _, row := range []struct {
			name, code string
			answer     ciphertoken.Introspection
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", resultsOnlyToken(caller.jkt, resultsTokenProject)},
			{"approve-only", "APPROVE_ONLY_TOKEN", approveOnlyAnswer(caller.jkt)},
			{"cut", "AS_OF_TOKEN_NOT_SERVED", cutTokenAnswer(t, caller.jkt, cut)},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.broker.Says(row.name, row.answer)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, caller.presenting(t, route.Method, route.Pattern, row.name, nil))
				if why := notTheGatesRefusal(response, row.code, cutText(cut.Time())); why != "" {
					t.Fatalf("%s without the mark %s, want 403 %s", introspectionDocument, why, row.code)
				}
				t.Logf("%s without the mark: %d %s", introspectionDocument, response.Code, gateRefusalOf(response).Code)
			})
		}
		if ran != 0 {
			t.Errorf("%s without the mark ran its handler %d times; want none", introspectionDocument, ran)
		}
	})

	t.Run("refusal-codes", func(t *testing.T) {
		_, document := readOpenAPI(t, apiV2)
		operation := func(path string) openAPIOperationForTest {
			row, exists := document.Paths[path]["get"]
			if !exists || row.RefusalCodes == nil {
				t.Fatalf("GET %s has no operation with x-refusal-codes", path)
			}
			return row
		}
		limited := []string{"APPROVE_ONLY_TOKEN", "RESULTS_ONLY_TOKEN", "READ_ONLY_TOKEN", "AS_OF_TOKEN_NOT_SERVED"}
		holds := func(name string, codes map[string]any, public bool) {
			for _, code := range limited {
				if _, exists := codes[code]; exists {
					t.Errorf("%s lists %s, which the route does not answer", name, code)
				}
			}
			for _, callerCode := range callerCodes {
				if _, exists := codes[callerCode.Name()]; exists == public {
					t.Errorf("%s lists %s: %t, want %t", name, callerCode.Name(), exists, !public)
				}
			}
		}
		holds(introspectionDocument, operation("/api/v2/openapi").RefusalCodes, true)
		holds(introspectionRead, openAPIOperationCodes(read), false)
		checked := openAPIOperationCodes(check)
		holds(introspectionCheck, checked, false)
		for _, code := range []apicode.Code{apicode.SignInRequired, apicode.KeyReused, apicode.KeyInFlight, apicode.KeyInvalid, apicode.KeyCommitted, apicode.AnswerNotKept} {
			if _, exists := checked[code.Name()]; exists {
				t.Errorf("%s lists %s, which no credential and no Idempotency-Key gets of it", introspectionCheck, code.Name())
			}
		}
		me := operation("/api/v2/me")
		for _, code := range limited[:2] {
			if got := me.RefusalCodes[code]; got != float64(http.StatusForbidden) {
				t.Errorf("GET /api/v2/me lists %s at %v, want 403", code, got)
			}
		}
	})

	t.Run("refusal-texts", func(t *testing.T) {
		rig := newBrokerTokenRig(t)
		caller := newBrokerCaller(t)
		for _, row := range []struct {
			name, code string
			answer     ciphertoken.Introspection
			listed     func(apiRoute) bool
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", resultsOnlyToken(caller.jkt, resultsTokenProject), func(route apiRoute) bool { return route.ResultsScope }},
			{"approve-only", "APPROVE_ONLY_TOKEN", approveOnlyAnswer(caller.jkt), func(route apiRoute) bool { return route.ApproveOnly }},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.broker.Says(row.name, row.answer)
				var message string
				for _, path := range []string{"/api/v2/me", "/api/v1/whoami", "/ws/live"} {
					response := rig.serve(caller.presenting(t, http.MethodGet, path, row.name, nil))
					if why := notTheGatesRefusal(response, row.code, ""); why != "" {
						t.Errorf("GET %s %s, want 403 %s", path, why, row.code)
					}
					got := gateRefusalOf(response).Error
					if path == "/api/v2/me" {
						message = got
					} else if got != message {
						t.Errorf("GET %s refusal message %q differs from GET /api/v2/me's %q", path, got, message)
					}
				}
				if !strings.HasSuffix(message, " and the caller-introspection routes (POST /api/v2/me/capability-checks, GET /api/v2/openapi): nothing ran") {
					t.Errorf("the shared %s refusal does not name the mounted caller-introspection routes: %q", row.code, message)
				}
				for _, route := range table {
					name := route.Method + " " + route.Pattern
					if row.listed(route) && !strings.Contains(message, name) {
						t.Errorf("the shared %s refusal does not name listed route %s", row.code, name)
					}
				}
			})
		}
	})
}

func introspectionInventoryProblems(table []apiRoute) []string {
	var problems []string
	mounted := map[string]bool{}
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		switch name {
		case introspectionDocument, introspectionCheck, introspectionRead:
			mounted[name] = true
			if !route.CallerIntrospection {
				problems = append(problems, name+" is mounted without CallerIntrospection")
			}
		default:
			if route.CallerIntrospection {
				problems = append(problems, name+" is not a caller-introspection route but carries CallerIntrospection")
			}
		}
	}
	for _, name := range []string{introspectionDocument, introspectionCheck} {
		if !mounted[name] {
			problems = append(problems, name+" is not mounted")
		}
	}
	return problems
}

func introspectionRoute(t *testing.T, table []apiRoute, name string) apiRoute {
	t.Helper()
	for _, route := range table {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("%s is not mounted", name)
	return apiRoute{}
}

// futureIntrospectionRead is the caller-introspection route callerIntrospectionRoutes names that
// no row mounts yet.
func futureIntrospectionRead() apiRoute {
	return mountRow(routeRow{
		Method: http.MethodGet, Pattern: "/me/invocations/{id}", Auth: authAny, Versions: onlyV2,
		Resource: "invocations", Kind: kindItem, Key: "{id}", Read: readNoHistory, CallerIntrospection: true,
	})[0]
}

func driveCallerIntrospectionAdmission(t *testing.T, routes []apiRoute) {
	t.Helper()
	database := storetest.Open(t)
	if err := writeCredentialClassRows(t.Context(), database); err != nil {
		t.Fatalf("write the credential classes' rows: %v", err)
	}
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store: database, oidc: issuer.verifier(t),
		identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
	}, serveDelegationForTest)
	cut := asof.CutAt(databaseClock(t, database).Add(-time.Hour))
	expected := map[string]struct {
		refusal string
		want    meV2
	}{
		"browser":               {want: meV2{Kind: "user", Person: new(brokerTestPerson)}},
		"person-broker":         {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession)}},
		"person-pod":            {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession)}},
		"project-scoped":        {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession)}},
		"project-scoped-unseen": {want: meV2{Kind: "agent", Person: new(unlistedPerson), Session: new(brokerTestSession)}},
		"service-broker":        {want: meV2{Kind: "agent", Service: new(brokerTestService), Session: new(brokerTestSession), SignInRequired: true}},
		"box-sign-in":           {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession), Scopes: []string{"person", "approve"}}},
		"results-only":          {refusal: "RESULTS_ONLY_TOKEN"},
		"approve-only":          {refusal: "APPROVE_ONLY_TOKEN"},
		"delegated":             {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession)}},
		"read-only-broker":      {want: meV2{Kind: "agent", Service: new(brokerTestReader), Session: new(brokerTestSession), Scopes: []string{"read"}}},
		"cut":                   {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Session: new(brokerTestSession), Cut: new(cutText(cut.Time())), Scopes: []string{"person", "read"}}},
		"read-only-personal":    {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Scopes: []string{"read"}}},
		"writing-personal":      {want: meV2{Kind: "agent", Person: new(brokerTestPerson), Scopes: []string{"person"}}},
		"shared-agent":          {want: meV2{Kind: "agent"}},
		"service-token":         {want: meV2{Kind: "agent", Service: new(serviceTokenSubject)}},
	}
	for _, class := range credentialClasses(t, issuer, cut, rig) {
		credential, named := expected[class.name]
		if !named {
			t.Fatalf("no answer of GET /api/v2/me is named for the class %s", class.name)
		}
		t.Run(class.name, func(t *testing.T) {
			me := rig.serve(class.request(t, http.MethodGet, "/api/v2/me", nil))
			if credential.refusal != "" {
				if why := notTheGatesRefusal(me, credential.refusal, ""); why != "" {
					t.Fatalf("GET /api/v2/me %s, want 403 %s", why, credential.refusal)
				}
			} else {
				if me.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/me = %d %s, want 200", me.Code, me.Body)
				}
				got := decodeBody[meV2](t, me)
				want := credential.want
				if got.Kind != want.Kind || !stringPointersEqual(got.Person, want.Person) ||
					!stringPointersEqual(got.Service, want.Service) || !stringPointersEqual(got.Session, want.Session) ||
					!stringPointersEqual(got.Cut, want.Cut) || got.SignInRequired != want.SignInRequired ||
					(want.Scopes != nil && !slices.Equal(got.Scopes, want.Scopes)) {
					t.Fatalf("GET /api/v2/me = %s, want kind=%s person=%v service=%v session=%v cut=%v scopes=%v sign_in_required=%t",
						me.Body, want.Kind, ptrText(want.Person), ptrText(want.Service), ptrText(want.Session), ptrText(want.Cut), want.Scopes, want.SignInRequired)
				}
			}
			switch class.name {
			case "cut":
				response := rig.serve(class.request(t, http.MethodGet, "/api/v2/block-schema", nil))
				if why := notTheGatesRefusal(response, "AS_OF_TOKEN_NOT_SERVED", cutText(cut.Time())); why != "" {
					t.Fatalf("GET /api/v2/block-schema %s, want 403 AS_OF_TOKEN_NOT_SERVED", why)
				}
			case "service-broker":
				response := rig.serve(class.request(t, http.MethodPost, "/api/v2/issues", nil))
				if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != "SIGN_IN_REQUIRED" {
					t.Fatalf("POST /api/v2/issues = %d %s, want 403 SIGN_IN_REQUIRED", response.Code, response.Body)
				}
			}
			for _, route := range routes {
				assertIntrospectionAdmits(t, rig.served, route, class.request(t, route.Method, readOnlyProbePath(route.Pattern), routeProbeBodyValue(route)))
			}
		})
	}
	t.Run("anonymous", func(t *testing.T) {
		route := routes[0]
		assertIntrospectionAdmits(t, rig.served, route, brokerRequest(t, route.Method, route.Pattern, nil, "", ""))
	})
}

// assertIntrospectionAdmits holds route, mounted behind every layer its row runs
// (routeHandler) with a stand-in for its handler, to running that handler once, with no cut, for
// request.
func assertIntrospectionAdmits(t *testing.T, served *server, route apiRoute, request *http.Request) {
	t.Helper()
	name := route.Method + " " + route.Pattern
	recorder := &cutRecorder{}
	route.Handler = recorder.handler
	mux := http.NewServeMux()
	mux.Handle(name, served.routeHandler(route))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !slices.Equal(recorder.runs, []string{""}) || response.Header().Get(contracts.DispatchAsOfHeader) != "" {
		t.Errorf("%s answered %d %s, handler saw cuts %q, %s header %q; want one handler run with no cut and 204",
			name, response.Code, strings.TrimSpace(response.Body.String()), recorder.runs,
			contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader))
	}
}
