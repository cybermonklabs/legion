package api

import (
	"cmp"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestARowsPolicyKeepsEachGate holds, for every row and every route file's declaration, each field
// of each apiRoute the table mounts for it, before applyApprovePolicy stamps the approve-only
// admission and applyDelegationPolicy the delegation grant, to the field routeFromPolicy builds
// from the route's Policy: a gate fact the Policy does not carry would be lost to every route built
// from one. It holds each fact a route file's declaration states to the field the table mounts too,
// so v1Route cannot leave one out. Each field of apiRoute is either compared or excluded by name, so
// a field added later fails here until it is one or the other.
func TestARowsPolicyKeepsEachGate(t *testing.T) {
	t.Parallel()
	compared := map[string]bool{
		"Method": true, "Pattern": true, "Caller": true, "VariesOnAsks": true, "Versions": true,
		"OfINFRA979": true, "Resource": true, "Kind": true, "Key": true, "TimeFields": true,
		"Position": true, "CrossProject": true, "Query": true, "Body": true, "Refusals": true,
		"List": true, "AdminsReach": true, "AccessAccountsReach": true, "PrivacyStoresReach": true, "Authorities": true, "CreatesCredential": true,
		"CreatesCredentialStates": true, "Scope": true, "ProjectOf": true, "SessionPath": true,
		"IDs": true, "Read": true, "CallerIntrospection": true, "CLI": true, "NoCommand": true,
		"DataChecks": true, "BodyLimit": true, "RefusesClosedOwner": true, "NoRequestKey": true, "NoSession": true,
		"Resumes": true, "AnswerHoldsSecret": true, "DocumentOwner": true, "StatusChangeForm": true,
		"AnswersLatency": true, "RefusesCut": true, "AbsentFields": true, "Freshness": true, "Sight": true,
		"Deadline": true, "Version": true, "ResultsScope": true,
		"DelegationRead": true, "Judge": true, "PublisherReads": true, "DeploysScope": true,
		"TargetsPathIssue": true, "OwnProjectOnly": true, "CacheControl": true,
	}
	excluded := map[string]string{
		"Description":            "the declaration's prose",
		"Handler":                "the declaration's own, bound to the server",
		"Shape":                  "the declaration's answer types, of which the success answer's type is compared below",
		"Replay":                 "a keyed hook bound to the server",
		"Reread":                 "a keyed hook that takes the server",
		"RefuseKey":              "a keyed hook that takes the server",
		"KeyedFor":               "a keyed hook of the row",
		"Successor":              "where the route moves, which the mount decides",
		"ApproveOnly":            "stamped by applyApprovePolicy",
		"ApproveStates":          "stamped by applyApprovePolicy",
		"ApproveApprovalAsks":    "stamped by applyApprovePolicy",
		"Delegation":             "stamped by applyDelegationPolicy",
		"DelegationState":        "stamped by applyDelegationPolicy",
		"storesNothing":          "computed by routes() across rows, and held below for each /api/v2 row",
		"columns":                "which kind of declaration mounted the route, and held below for each /api/v2 row",
		"ref":                    "the declaration's reference",
		"replaces":               "the reference of the row whose route a module's operation serves, which no row has",
		"handlerKey":             "the declaration's handler key, which binds its handler",
		"hooks":                  "the lookups of a module operation's binding, which no row has",
		"DecisionBlockExempt":    "the reason the route leaves an ask block unrefused, which no layer reads",
		"GoingExempt":            "why the going catalogue leaves the route's write out, which the going test reads and no layer reads",
		"ProjectScopedCallers":   "that every caller holds a project-scoped credential, which the route tour reads and no layer reads",
		"WritesContent":          "that the route writes a document's content, which the document emitter reads for the request body's delete count and no layer reads",
		"AuthorizeRequestKey":    "a keyed hook bound to the server",
		"AuthorizeStoredSuccess": "a keyed hook bound to the server",
	}
	var undecided []string
	for _, field := range routeFieldsOf(reflect.TypeFor[apiRoute]()) {
		if _, skipped := excluded[field]; !compared[field] && !skipped {
			undecided = append(undecided, field)
		}
	}
	if len(undecided) > 0 {
		t.Fatalf("apiRoute fields neither compared nor excluded by name: %s", strings.Join(undecided, ", "))
	}

	served := &server{deps: Deps{TestHooksEnabled: true}}
	walked := 0
	hold := func(mounted apiRoute, policy Policy, query any, body requestBody, response any) {
		walked++
		built := routeFromPolicy(routing.OperationFacts{
			Huma:    huma.Operation{Method: mounted.Method, Path: mounted.Pattern},
			Policy:  policy,
			Query:   query,
			Body:    body,
			Answers: routing.AnswerSet{Response: response},
		})
		name := mounted.Method + " " + mounted.Pattern
		want, got := reflect.ValueOf(mounted), reflect.ValueOf(built)
		for field := range compared {
			if wanted, fromPolicy := want.FieldByName(field).Interface(), got.FieldByName(field).Interface(); !reflect.DeepEqual(wanted, fromPolicy) {
				t.Errorf("%s: its Policy builds %s %#v, and the table mounts %#v", name, field, fromPolicy, wanted)
			}
		}
		if reflect.TypeOf(built.Shape.Response) != reflect.TypeOf(response) {
			t.Errorf("%s: its Policy builds a success answer of %T, and the table answers %T", name, built.Shape.Response, response)
		}
	}
	renamed := map[string]string{"WriteClass": "Scope", "ID": "IDs"}
	mountsAsStated := func(mounted apiRoute, declaration routeDecl) {
		stated, got := reflect.ValueOf(declaration), reflect.ValueOf(mounted)
		for field := range reflect.TypeFor[routeDecl]().Fields() {
			name, value := cmp.Or(renamed[field.Name], field.Name), stated.FieldByIndex(field.Index)
			if name == "Pattern" || !compared[name] || value.IsZero() {
				continue
			}
			if states, mounts := value.Interface(), got.FieldByName(name).Interface(); !reflect.DeepEqual(states, mounts) {
				t.Errorf("%s %s: its declaration states %s %#v, and the table mounts %#v", mounted.Method, mounted.Pattern, field.Name, states, mounts)
			}
		}
		if mounts := slices.Contains(mounted.Refusals, refPrefixAmbiguousRefusal); mounts != declaration.ResolvesQueryIDPrefix {
			t.Errorf("%s %s: its declaration states ResolvesQueryIDPrefix %t, and the table mounts its refusal: %t",
				mounted.Method, mounted.Pattern, declaration.ResolvesQueryIDPrefix, mounts)
		}
	}
	for _, declaration := range packageRegistries().declarations() {
		mounted := []apiRoute{v1Route(served, declaration)}
		if declaration.TestHook {
			mounted = testHookRoutes(served, declaration)
		}
		for _, route := range mounted {
			mountsAsStated(route, declaration)
			hold(route, route.policy(), nil, requestBody{}, declaration.Shape.Response)
		}
	}
	for _, row := range served.routeRows() {
		for _, route := range mountRow(row) {
			hold(route, row.policy(), row.Query, row.Body, row.Shape.Response)
			if route.Version != apiV2 {
				continue
			}
			// A module operation replaces a row: it is mounted as a row is (columns), and reports no
			// write recipients where the row is a computation, as routes() marks the row.
			built := routeFromPolicy(routing.OperationFacts{Huma: huma.Operation{Method: route.Method, Path: route.Pattern}, Policy: row.policy()})
			if !built.columns || built.storesNothing != (row.Kind == kindComputation) {
				t.Errorf("%s %s: its Policy builds columns %t and storesNothing %t, want true and %t",
					route.Method, route.Pattern, built.columns, built.storesNothing, row.Kind == kindComputation)
			}
		}
	}
	if walked == 0 {
		t.Fatal("the walk held no route")
	}
}

func routeFieldsOf(route reflect.Type) []string {
	var fields []string
	for field := range route.Fields() {
		if field.Anonymous {
			fields = append(fields, routeFieldsOf(field.Type)...)
			continue
		}
		fields = append(fields, field.Name)
	}
	return fields
}

// TestAModuleDefaultSetsNoFactOnlyADeclarationStates: Register refuses a table whose module's
// default policy decides who its routes admit, or whether register keys them, naming the module
// and each such field; a default that sets only facts a default may fill mounts. Each table is
// the package's own declarations in fresh registries, with v1legacy's defaults set.
func TestAModuleDefaultSetsNoFactOnlyADeclarationStates(t *testing.T) {
	t.Parallel()
	withDefaults := func(defaults Policy) routeRegistries {
		registries := withRouteRegistry(packageRegistries().declarations())
		registries.v1Legacy.defaults = defaults
		return registries
	}
	refusal := registerRefusalOf(t, withDefaults(Policy{
		Caller: callerRule{Kind: callerSignedIn}, Sight: sightOpenOnly, NoRequestKey: true, VariesOnAsks: true, Freshness: 1,
		Delegation: delegationResolve, DelegationState: "resolved", DelegationRead: true,
	}))
	for _, field := range []string{"Caller", "Sight", "NoRequestKey", "Delegation", "DelegationState", "DelegationRead"} {
		if want := "module v1legacy: its default policy sets " + field + ", which only a route's own declaration states"; !strings.Contains(refusal, want) {
			t.Errorf("Register refused a default setting operation-only fields with %q, want it to name %q", refusal, want)
		}
	}
	for _, field := range []string{"VariesOnAsks", "Freshness"} {
		if strings.Contains(refusal, "sets "+field) {
			t.Errorf("Register refused %s, a fact a default may fill: %q", field, refusal)
		}
	}
	if refusal := registerRefusalOf(t, withDefaults(Policy{VariesOnAsks: true, Freshness: 1})); refusal != "" {
		t.Errorf("Register refused a default setting only VariesOnAsks and Freshness: %q", refusal)
	}
}

// TestTheStatusChangeAndAnswersLatencyComeFromPolicy: the chain adds the status-change refusal
// form and times the answers read by the route's policy, whatever the route is named. A made-up
// row that states StatusChangeForm answers its handler's refusal with changed:[] as its last
// member, and the same row without it answers the refusal as written; a made-up row that states
// AnswersLatency is timed into the server's Latency, and the same row without it is not. The
// status change states its form, both answers reads state their timing, and no other route of the
// table states either.
func TestTheStatusChangeAndAnswersLatencyComeFromPolicy(t *testing.T) {
	t.Parallel()
	_, _, deps := newTestServer(t, testServerOptions{clock: clocktest.New(time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC))})
	var timed atomic.Int32
	deps.AnswersLatency = sessionanswers.NewLatency(func() time.Time {
		timed.Add(1)
		return time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	})
	served := register(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })

	refusingRow := func(statusChangeForm, answersLatency bool) apiRoute {
		row := madeUpRow()
		row.Caller = callerRule{Kind: callerNone}
		row.Read = readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory}
		row.StatusChangeForm, row.AnswersLatency = statusChangeForm, answersLatency
		row.Handler = func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"code": "WIDGET_INPUT", "error": "the widget is not one"})
		}
		return mountRow(row)[1]
	}
	answer := func(route apiRoute) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		served.routeHandler(route).ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), route.Method, route.Pattern, nil))
		return response
	}
	for _, form := range []bool{true, false} {
		response := answer(refusingRow(form, false))
		if carries := strings.HasSuffix(strings.TrimSpace(response.Body.String()), `"changed":[]}`); response.Code != http.StatusBadRequest || carries != form {
			t.Errorf("a made-up row stating StatusChangeForm %v answered %d %s, want 400 with changed:[] %v",
				form, response.Code, response.Body.String(), form)
		}
	}
	for _, latency := range []bool{true, false} {
		before := timed.Load()
		answer(refusingRow(false, latency))
		if read := timed.Load() != before; read != latency {
			t.Errorf("a made-up row stating AnswersLatency %v was timed %v, want %v", latency, read, latency)
		}
	}

	var forms, timedRoutes []string
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		if route.StatusChangeForm {
			forms = append(forms, name)
		}
		if route.AnswersLatency {
			timedRoutes = append(timedRoutes, name)
		}
	}
	if want := []string{"POST /api/v1/issues/{key}/status-change"}; !slices.Equal(forms, want) {
		t.Errorf("the routes stating StatusChangeForm are %q, want %q", forms, want)
	}
	slices.Sort(timedRoutes)
	if want := []string{"GET /api/v1/agents/{session_id}/answers", "GET /api/v2/agents/{session_id}/answers"}; !slices.Equal(timedRoutes, want) {
		t.Errorf("the routes stating AnswersLatency are %q, want %q", timedRoutes, want)
	}
}

// TestTheLiveSocketRefusesACutByItsPolicy: the limited-token gate refuses a credential that carries
// a cut on a route whose policy refuses one (RefusesCut), whatever the route is named, and the live
// socket's route states it. A made-up read of kind answers that states RefusesCut answers a token
// cut an hour ago 403 AS_OF_TOKEN_NOT_SERVED, naming the cut, and runs nothing; the same read
// without it runs its handler at the cut.
func TestTheLiveSocketRefusesACutByItsPolicy(t *testing.T) {
	t.Parallel()
	if socket := socketRoute(liveSocketPattern); !socket.RefusesCut || socket.Method+" "+socket.Pattern != "GET /ws/live" {
		t.Fatalf("the live socket passes the gate %s %s refusing a cut %v, want GET /ws/live refusing it", socket.Method, socket.Pattern, socket.RefusesCut)
	}
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	caller := newBrokerCaller(t)
	cut := asof.CutAt(databaseClock(t, rig.database).Add(-time.Hour))
	const token = "a-cut-token-on-a-route-that-refuses-cuts"
	sayCutToken(t, rig, caller, token, cut)
	for _, refuses := range []bool{true, false} {
		row := madeUpRow()
		row.Read = readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the widgets answer what they were then."}
		row.RefusesCut = refuses
		route := mountRow(row)[1]
		recorder := &cutRecorder{}
		route.Handler = recorder.handler
		response := httptest.NewRecorder()
		rig.served.routeHandler(route).ServeHTTP(response, caller.presenting(t, route.Method, route.Pattern, token, nil))
		if refuses {
			if why := notTheGatesRefusal(response, contracts.DispatchAsOfTokenNotServed, cutText(cut.Time())); why != "" || len(recorder.runs) != 0 {
				t.Errorf("a read stating RefusesCut %s and ran its handler %d times, want the gate's 403 and no run", why, len(recorder.runs))
			}
			continue
		}
		if response.Code != http.StatusNoContent || !slices.Equal(recorder.runs, []string{cut.String()}) {
			t.Errorf("a read stating no RefusesCut answered %d %s with its handler's cuts %q, want 204 and one run at %s",
				response.Code, response.Body.String(), recorder.runs, cut)
		}
	}
}
