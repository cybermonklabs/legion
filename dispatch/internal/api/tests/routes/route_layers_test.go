//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/usecases"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
)

func TestEachRouteIsJudgedByTheLayersItsRequestMeets(t *testing.T) {
	const routesOwn = -1
	var met, judged []int
	table := api.RouteLayerTableForTest()
	recording := make([]api.RouteLayerForTest, len(table))
	for row, layer := range table {
		recording[row] = *api.NewRouteLayerForTest(api.RouteLayerFieldsForTest{
			Applies: api.RouteLayerAppliesForTest(&layer),
			Wrap: func(_ *api.ServerForTest, _ core.ApiRouteForTest, next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					met = append(met, row)
					next(w, r)
				}
			},
			Judge: func(*api.ServerForTest, context.Context, core.QueryerForTest, core.RuleCallerForTest, *core.RuleStepForTest, []byte) (requestkit.LayerJudgementForTest, error) {
				judged = append(judged, row)
				return requestkit.LayerJudgementForTest{}, nil
			},
		})
	}
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})
	routes := core.RoutesAndEntries(apptest.Table(true))
	visits := apptest.VisitsOfEntries(t, true, apptest.EveryRoute)
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		var want []int
		for row, layer := range slices.Backward(table) {
			if api.RouteLayerAppliesForTest(&layer)(route) {
				want = append(want, row)
			}
		}

		met, judged = nil, nil
		route.Handler = func(http.ResponseWriter, *http.Request) { met = append(met, routesOwn) }
		api.ServerThroughLayersForTest(served, recording, route)(httptest.NewRecorder(), httptest.NewRequest(route.Method, "/", nil))
		if !slices.Equal(met, append(slices.Clone(want), routesOwn)) {
			t.Errorf("%s: a request meets the rows %v (%d is the route's handler), want that after %v", name, met, routesOwn, want)
		}
		admitted, err := api.ServerLayersAdmitForTest(served, context.Background(), nil, nil, core.RuleCallerForTest{},
			core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{}, SentPath: "/"}), nil, recording)
		if err != nil || !admitted || !slices.Equal(judged, want) {
			t.Errorf("%s: layersAdmit answers %t and %v after the judges of the rows %v, want it admitted after %v", name, admitted, err, judged, want)
		}
		visits.Add(route)
	}
}

func TestTheLimitedTokenJudgeRefusesAServiceCallerAsItsGate(t *testing.T) {
	t.Parallel()
	served := &api.ServerForTest{Server: &core.Server{}}
	(*api.ServerPublisherRefusalForTest(served)) = api.LegionPublisherRefusalForForTest(api.ServerRoutesForTest(served))
	judgeService, publisherService := cipheroauth.DispatchJudge, "legion-full-suite-publisher"
	dispatchJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ReadOnly: true, ProjectScope: cipheroauth.ProjectScopeNone}}
	writingJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ProjectScope: cipheroauth.ProjectScopeNone}}
	projectJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ReadOnly: true, ProjectScope: cipheroauth.ProjectScopeNone, Projects: []string{"D"}}}
	writingPublisher := model.Actor{Kind: "session", ID: "publisher", Service: &publisherService, Credential: &model.Credential{}}
	readingPublisher := model.Actor{Kind: "session", ID: "publisher", Service: &publisherService, Credential: &model.Credential{ReadOnly: true}}
	publisherNamedAccount := model.Actor{Service: &publisherService,
		Credential: &model.Credential{ServiceAccount: true, ServiceAccountIssuer: "https://issuer.example"}}
	unauthorized := testserver.LayerVerdict{Refusal: *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: http.StatusUnauthorized, Code: apicode.Unauthorized.Name(), Message: "invalid bearer token"})}
	publisherRefused := testserver.LayerVerdict{Refusal: *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: http.StatusForbidden, Code: apicode.ReadOnlyToken.Name(), Message: (*api.ServerPublisherRefusalForTest(served))})}
	for _, row := range []struct {
		name, route, path string
		actor             model.Actor
		broker            bool
		want              testserver.LayerVerdict
	}{
		{"the Dispatch judge's read-only credential on a write", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1", dispatchJudge, true, unauthorized},
		{"the Dispatch judge's credential that is not read-only on caller introspection", apitest.IntrospectionInvocation, "/api/v2/me/invocations/one", writingJudge, true, unauthorized},
		{"the Dispatch judge's credential that names a project on caller introspection", apitest.IntrospectionInvocation, "/api/v2/me/invocations/one", projectJudge, true, unauthorized},
		{"the Legion publisher's writing credential on a write", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1", writingPublisher, true, publisherRefused},
		{"the Legion publisher's read-only credential on a read other than its staging records", "GET /api/v2/issues/{key}", "/api/v2/issues/D-1", readingPublisher, true, publisherRefused},
		{"a service-account token whose subject is the Legion publisher's name, which the gate does not resolve", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1",
			publisherNamedAccount, false, testserver.LayerVerdict{Passed: true}},
	} {
		route := apptest.TableRoute(t, row.route)
		request := httptest.NewRequest(route.Method, row.path, nil)
		if row.broker {
			request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: row.actor})))
		}
		request = testserver.VersionedRequest(route, request)
		gate := testserver.GateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc {
			return api.ServerRefuseLimitedTokenForTest(served, route, next)
		}, request)
		judged, err := api.ServerJudgeLimitedTokenForTest(served, context.Background(), nil, *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: row.actor, Credential: row.actor.Credential, Broker: row.broker}),
			core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"key": "D-1"}}), nil)
		judge := testserver.JudgeVerdict(t, served, request, judged, err)
		if gate != row.want || judge != row.want {
			t.Errorf("%s: the gate answers %+v and its judge %+v, want both %+v", row.name, gate, judge, row.want)
		}
	}
}

func TestTheCallerJudgesRefuseAsTheirGates(t *testing.T) {
	t.Parallel()
	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{IssueCreateScope: true}})
	project := "D"
	member, limited := model.Viewer{Person: "member@example.com", Open: true}, model.Viewer{Person: "limited@example.com", Restricted: true}
	session := func(scopes ...string) model.Actor {
		return model.Actor{Kind: "session", ID: "s-own", Proven: true, Project: &project, Credential: &model.Credential{Session: "s-own", Scopes: scopes}}
	}
	callers := []struct {
		name   string
		actor  model.Actor
		human  bool
		viewer model.Viewer
		names  *model.Actor
	}{
		{name: "a person at a browser", actor: model.Actor{Kind: "user", ID: "member@example.com", Credential: core.PersonCredentialForTest, Proven: true}, human: true, viewer: member},
		{name: "a limited member at a browser", actor: model.Actor{Kind: "user", ID: "limited@example.com", Credential: core.PersonCredentialForTest, Proven: true}, human: true, viewer: limited},
		{name: "a session's token with no scope", actor: session(), viewer: member},
		{name: "a session's token holding person", actor: session(model.ScopePerson), viewer: member},
		{name: "a session's token holding issue-create", actor: session(model.ScopeIssueCreate), viewer: member},
		{name: "the shared token", actor: model.Actor{Credential: core.ScopelessCredentialForTest}, viewer: member},
		{name: "the shared token naming the path's session", actor: model.Actor{Credential: core.ScopelessCredentialForTest}, viewer: member, names: &model.Actor{Kind: "session", ID: "s-path"}},
		{name: "the shared token naming another session", actor: model.Actor{Credential: core.ScopelessCredentialForTest}, viewer: member, names: &model.Actor{Kind: "session", ID: "s-other"}},
	}
	writers := []core.CallerKindForTest{
		core.CallerSignedInForTest, core.CallerPersonForTest, core.CallerBearerForTest, core.CallerIssueCreatorForTest, core.CallerFollowerForTest,
		core.CallerIssueCloserForTest,
	}
	refused := map[core.CallerKindForTest]bool{}
	judgedForItsCaller := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest && route.Method != http.MethodGet && slices.Contains(writers, route.Caller.Kind)
	}
	visits := apptest.VisitsOfEntries(t, false, judgedForItsCaller)
	for _, route := range core.RoutesAndEntries(apptest.Table(false)) {
		name := route.Method + " " + route.Pattern
		if !judgedForItsCaller(route) {
			continue
		}
		values := core.StepPathForTest{"key": project, "session_id": "s-path"}
		for _, caller := range callers {
			decoded := core.NewV2RequestForTest(core.V2RequestFieldsForTest{BodyRead: true})
			var body []byte
			var err error
			switch route.Caller.Kind {
			case core.CallerFollowerForTest:
				body, err = json.Marshal(core.ActorInputForTest{Actor: caller.names})
			case core.CallerIssueCloserForTest:
				body = []byte(`{"request_id": "00000000-0000-4000-8000-000000000001", "expected_revision": 0}`)
			}
			if body != nil {
				if err == nil {
					decoded, err = usecases.V2DecoderDecodeBodyForTest(usecases.MustV2DecoderForTest(route), values, body)
				}
				if err != nil {
					t.Fatalf("%s, %s: decode the body the request sends: %v", name, caller.name, err)
				}
			}
			request := httptest.NewRequest(route.Method, "/", nil)
			for name, value := range values {
				request.SetPathValue(name, value)
			}
			ctx := context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: caller.actor, Human: caller.human}))
			request = testserver.VersionedRequest(route, requestkit.WithDecodedV2ForTest(request.WithContext(core.WithHeldViewerForTest(ctx, caller.viewer)), decoded))
			gate := testserver.GateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc {
				return api.ServerGateCallerScopesForTest(served, route, api.ServerGateCallerRuleForTest(served, route, api.ServerGateCallerRuleLateForTest(served, route, next)))
			}, request)
			judge := testserver.LayerVerdict{Passed: true}
			for _, row := range []api.LayerJudgeForTest{api.ServerJudgeCallerScopesForTest, api.ServerJudgeCallerRuleForTest, api.ServerJudgeCallerRuleLateForTest} {
				judged, err := row(served, context.Background(), nil,
					*core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: caller.actor, Human: caller.human, Credential: caller.actor.Credential, Viewer: caller.viewer}),
					core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: values, Decoded: decoded}), nil)
				if judge = testserver.JudgeVerdict(t, served, request, judged, err); !judge.Passed {
					break
				}
			}
			if gate != judge {
				t.Errorf("%s, %s: the caller gate answers %+v and its judges %+v, want both alike", name, caller.name, gate, judge)
			}
			refused[route.Caller.Kind] = refused[route.Caller.Kind] || !gate.Passed
		}
		visits.Add(route)
	}
	for _, kind := range []core.CallerKindForTest{core.CallerPersonForTest, core.CallerBearerForTest, core.CallerIssueCreatorForTest, core.CallerFollowerForTest, core.CallerIssueCloserForTest} {
		if !refused[kind] {
			t.Errorf("no route of the caller rule %s refused a caller of this test", requestkit.CallerKindNameForTest(kind))
		}
	}
}
