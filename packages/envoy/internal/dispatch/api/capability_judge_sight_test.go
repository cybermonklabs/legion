package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheSightJudgePassesUnreadEachCallerTheGatePasses(t *testing.T) {
	t.Parallel()
	const (
		accountSubject = "system:serviceaccount:stores:membership"
		unlisted       = "system:serviceaccount:stores:unlisted"
		missing        = "MISSING"
	)
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{
		admins: []string{accessAdmin}, accessAccounts: []ServiceSubject{{Subject: accountSubject}}, privacyStores: privacyTestStores(),
	})
	mounted := map[string]apiRoute{}
	for _, route := range served.routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	routeOf := func(name string, auth routeAuth, reaches func(apiRoute) bool) apiRoute {
		route, held := mounted[name]
		if !held || route.Auth != auth || !reaches(route) || route.Sight != sightPath {
			t.Fatalf("%s is not mounted as this test reads it: held %v, %+v", name, held, route)
		}
		return route
	}
	privacy := routeOf("GET /api/v2"+projectPrivacyStatePattern, authAny, func(route apiRoute) bool {
		return route.PrivacyStoresReach && !route.AdminsReach && !route.AccessAccountsReach
	})
	access := routeOf("GET /api/v2/projects/{key}/access", authAny, func(route apiRoute) bool {
		return route.AdminsReach && !route.PrivacyStoresReach && !route.AccessAccountsReach
	})
	membership := routeOf("GET /api/v2/projects/{key}/membership", authBearer, func(route apiRoute) bool {
		return route.AccessAccountsReach && !route.PrivacyStoresReach && !route.AdminsReach
	})
	service := func(subject string) model.Actor {
		return model.Actor{Service: &subject, Credential: serviceAccountCredential}
	}
	person := func(login string) model.Actor {
		return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
	}
	partial := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PHASE"}}
	administrator := partial
	administrator.Person = accessAdmin
	for _, row := range []struct {
		name   string
		route  apiRoute
		actor  model.Actor
		human  bool
		viewer model.Viewer
		passes bool
	}{
		{"a person signed in on a route only a bearer reaches", membership, person(brokerTestPerson), true, partial, true},
		{"a person signed in on a route any caller reaches", privacy, person(brokerTestPerson), true, partial, false},
		{"a listed privacy store on a route privacy stores reach", privacy, service(privacyTestStoreSubject), false, partial, true},
		{"an unlisted service account on that route", privacy, service(unlisted), false, partial, false},
		{"a listed privacy store on a route privacy stores do not reach", membership, service(privacyTestStoreSubject), false, partial, false},
		{"a caller whose viewer sees every row", privacy, service(unlisted), false, model.Viewer{Open: true}, true},
		{"an administrator signed in on a project's access record", access, person(accessAdmin), true, administrator, true},
		{"an administrator signed in on a route administrators do not reach", privacy, person(accessAdmin), true, administrator, false},
		{"a listed access account on a project's membership answer", membership, service(accountSubject), false, partial, true},
		{"a listed access account on a route access accounts do not reach", privacy, service(accountSubject), false, partial, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequest(row.route.Method, strings.Replace(row.route.Pattern, "{key}", missing, 1), nil)
			request.SetPathValue("key", missing)
			if !row.human {
				request.Header.Set("Authorization", "Bearer sight-probe")
			}
			held := context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: row.actor, human: row.human})
			request = request.WithContext(withHeldViewer(held, row.viewer))
			gatePasses := false
			response := httptest.NewRecorder()
			served.holdToSightClass(row.route, func(http.ResponseWriter, *http.Request) { gatePasses = true })(response, request)
			if !gatePasses && (response.Code != http.StatusNotFound || gateRefusalOf(response).Code != apicode.ProjectNotFound.Name()) {
				t.Fatalf("the gate answered %d %s, want it to pass the caller on or refuse the project's row 404 %s",
					response.Code, response.Body.String(), apicode.ProjectNotFound.Name())
			}
			if gatePasses != row.passes {
				t.Errorf("the gate passes the caller on without reading the project's row: %v, want %v", gatePasses, row.passes)
			}
			route := row.route
			caller := ruleCaller{actor: row.actor, human: row.human, credential: row.actor.Credential, viewer: row.viewer}
			judged, err := served.judgeSight(context.Background(), database.Pool, caller, &ruleStep{route: &route, path: stepPath{"key": missing}}, nil)
			switch {
			case err != nil:
				t.Fatalf("the judge's sight step: %v", err)
			case judged.refusal != nil || judged.inputRefusal != nil || judged.unreadInHandler || judged.atCall != nil:
				t.Fatalf("the judge's sight step answered refusal %v, input refusal %v, unread in the handler %v, at-call %v",
					judged.refusal, judged.inputRefusal, judged.unreadInHandler, judged.atCall)
			case judged.marked == nil:
				t.Fatal("the judge's sight step answered no context for the step to go on with")
			}
			if judgePasses := !judged.unreadable; judgePasses != row.passes {
				t.Errorf("the judge's sight step passes the caller without reading the project's row: %v, want %v", judgePasses, row.passes)
			}
		})
	}
}
