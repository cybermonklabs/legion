package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	frozenRoute = "GET /api/v1"
	frozenKey   = api.HandlerKey("scratch.index")
)

// frozenBy is a module that handles the frozen route by answering its own server's
// Deps.NewIssueLabel.
func frozenBy(name string) app.Module {
	return app.Module{Name: name, Build: func(deps api.Deps) app.Built {
		return app.Built{Frozen: map[api.HandlerKey]http.HandlerFunc{
			frozenKey: func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, deps.NewIssueLabel) },
		}}
	}}
}

// TestEachServerServesItsOwnFrozenHandler: a frozen /api/v1 row is served by the handler that the
// module bound to its key when it was built for that server, so two servers of one process each
// answer from their own dependencies.
func TestEachServerServesItsOwnFrozenHandler(t *testing.T) {
	t.Parallel()
	modules := append(app.Modules(), frozenBy("scratch"))
	names := []string{"the first server", "the second server"}
	var servers []app.Composition
	// Both are built before either mounts, so a handler that one server shares with the other
	// answers for the wrong one.
	for _, name := range names {
		servers = append(servers, app.Build(modules, api.WithFrozenHandlerKey(t, api.Deps{NewIssueLabel: name}, frozenRoute, frozenKey)))
	}
	for index, server := range servers {
		mux := http.NewServeMux()
		testcleanup.Add(t, server.Mount(mux, t.Context()).Wait)
		method, path, _ := strings.Cut(frozenRoute, " ")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), method, path, nil))
		if response.Code != http.StatusOK || response.Body.String() != names[index] {
			t.Errorf("%s of %s answered %d %q, want 200 and its own handler's %q", frozenRoute, names[index], response.Code, response.Body.String(), names[index])
		}
	}
}

// TestTheServerRefusesAHandlerKeyThatDoesNotBindOneModuleToOneRow: a server does not start with a
// frozen row that no module handles, a key that two modules bind, or a key that no frozen row
// names, and its refusal names the key.
func TestTheServerRefusesAHandlerKeyThatDoesNotBindOneModuleToOneRow(t *testing.T) {
	t.Parallel()
	frozen := api.WithFrozenHandlerKey(t, api.Deps{}, frozenRoute, frozenKey)
	unhandled := app.Module{Name: "scratch", Build: func(api.Deps) app.Built {
		return app.Built{Frozen: map[api.HandlerKey]http.HandlerFunc{frozenKey: nil}}
	}}
	for _, refused := range []struct {
		why     string
		modules []app.Module
		deps    api.Deps
		want    string
	}{
		{"a frozen row whose key no module binds", app.Modules(), frozen,
			"v1legacy: GET /api/v1 names the handler key scratch.index, which no module binds"},
		{"a key two modules bind", append(app.Modules(), frozenBy("scratch"), frozenBy("other")), frozen,
			"the handler key scratch.index is bound by scratch and by other"},
		{"a key no frozen row names", append(app.Modules(), frozenBy("scratch")), api.Deps{},
			"scratch binds the handler key scratch.index, which no frozen row names"},
		{"a key bound to a nil handler", append(app.Modules(), unhandled), frozen,
			"v1legacy: GET /api/v1 has no handler"},
	} {
		t.Run(refused.why, func(t *testing.T) {
			if refusal := apptest.StartRefusal(t, refused.modules, refused.deps); !strings.Contains(refusal, refused.want) {
				t.Errorf("the server's start refused %q, want it to hold %q", refusal, refused.want)
			}
		})
	}
}

type paint struct {
	Colour string `json:"colour"`
}

type (
	paintInput  = routing.In[struct{}, paint]
	paintOutput struct {
		Status int
		Body   paint
	}
	paintHandler = func(context.Context, *paintInput) (*paintOutput, error)
)

func paints(context.Context, *paintInput) (*paintOutput, error) {
	return &paintOutput{Status: http.StatusOK}, nil
}

// paintOperation is an operation of module scratch that writes to the project its path names, with
// each field that change sets.
func paintOperation(change func(*routing.Operation[paintInput, paintOutput])) routing.Operation[paintInput, paintOutput] {
	operation := routing.Operation[paintInput, paintOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/paints", Description: "Paint the project."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		},
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: paint{}},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: paint{}},
	}
	if change != nil {
		change(&operation)
	}
	return routing.Declare(routing.NewSet("scratch", routing.Policy{}), operation)
}

func serving(name string, bindings ...routing.Binding) app.Module {
	return app.Module{Name: name, Build: func(api.Deps) app.Built { return app.Built{Operations: bindings} }}
}

// composedAt is the route of module scratch that a composition holds at the /api/v2 path of
// binding's operation.
func composedAt(t *testing.T, binding routing.Binding) api.Route {
	t.Helper()
	composition := app.Build(append(app.Modules(), serving("scratch", binding)), api.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the operation: %s", strings.Join(composition.Faults, "; "))
	}
	ref := binding.Facts().Ref
	for _, route := range composition.Routes {
		if route.Module == "scratch" && route.Key() == ref.Method+" /api/v2"+ref.Path {
			return route.Route
		}
	}
	t.Fatalf("the composition holds no route of %s %s", ref.Method, ref.Path)
	return api.Route{}
}

// TestTheCompositionHoldsEachOperationAtItsVersions: a module's operation is in the composed list,
// under its module, at each version it is served at, with its policy and its description, and it is
// one declaration at both.
func TestTheCompositionHoldsEachOperationAtItsVersions(t *testing.T) {
	t.Parallel()
	both := routing.Bind(paintOperation(nil), paints, routing.Hooks{})
	onlyV2 := routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
		operation.Huma.Path, operation.Policy.Versions = "/projects/{key}/varnishes", routing.OnlyV2
		operation.GoingExempt = "no tool varnishes"
	}), paints, routing.Hooks{})
	composition := app.Build(append(app.Modules(), serving("scratch", both, onlyV2)), api.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the operations: %s", strings.Join(composition.Faults, "; "))
	}
	var held []string
	refs := map[api.RouteRef]bool{}
	for _, route := range composition.Routes {
		if route.Module != "scratch" {
			continue
		}
		held = append(held, route.Key())
		refs[route.Ref()] = true
		if policy := route.Policy(); policy.Scope != routing.ScopeProject || policy.ProjectOf != routing.ProjectPathProject {
			t.Errorf("%s holds the policy %+v, want its operation's", route.Key(), policy)
		}
		if description := api.RouteDescription(route.Route); description != "Paint the project." {
			t.Errorf("%s is described %q, want its operation's description", route.Key(), description)
		}
		if exempt, want := api.GoingExempt(route.Route), map[bool]string{true: "no tool varnishes"}[strings.HasSuffix(route.Pattern(), "/varnishes")]; exempt != want {
			t.Errorf("%s is left out of the going catalogue for %q, want %q", route.Key(), exempt, want)
		}
	}
	want := []string{"POST /api/v1/projects/{key}/paints", "POST /api/v2/projects/{key}/paints", "POST /api/v2/projects/{key}/varnishes"}
	if !slices.Equal(held, want) {
		t.Errorf("the composition holds %q of module scratch, want %q", held, want)
	}
	if len(refs) != 2 {
		t.Errorf("the 3 routes of 2 operations hold %d references, want one for each operation", len(refs))
	}
}

// TestTheServerRefusesAnOperationItCannotServe: a server does not start with an operation that has
// no handler, that another module or package api declares, or whose policy a refusal of the route
// table names, and its refusal names the route.
func TestTheServerRefusesAnOperationItCannotServe(t *testing.T) {
	t.Parallel()
	const path = "POST /api/v2/projects/{key}/paints"
	bound := routing.Bind(paintOperation(nil), paints, routing.Hooks{})
	for _, refused := range []struct {
		why    string
		module app.Module
		want   string
	}{
		{"a nil handler", serving("scratch", routing.Bind(paintOperation(nil), paintHandler(nil), routing.Hooks{})),
			"scratch: " + path + " has no handler"},
		{"another module's operation", serving("other", bound), "other: " + path + " is a route of module scratch"},
		{"an operation bound twice", serving("scratch", bound, bound), path + " is declared by scratch and by scratch"},
		{"a route of package api", serving("scratch", routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Huma.Path = "/issues"
		}), paints, routing.Hooks{})), "POST /api/v2/issues is declared by api and by scratch"},
		{"no write scope", serving("scratch", routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Policy.Scope = ""
		}), paints, routing.Hooks{})), "scratch: " + path + " is a write with no write scope"},
		{"no caller rule", serving("scratch", routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Policy.Caller = routing.Caller{}
		}), paints, routing.Hooks{})), path + ": states no caller rule (Caller)"},
		{"no hook for a check its policy makes", serving("scratch", bound), "POST /projects/{key}/paints of module scratch: its policy reads the Project hook, and its binding gives none"},
		{"no sight class", serving("scratch", routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Policy.Sight = routing.SightUnset
		}), paints, routing.Hooks{})), path + ": no sight class"},
	} {
		t.Run(refused.why, func(t *testing.T) {
			if refusal := apptest.StartRefusal(t, append(app.Modules(), refused.module), api.Deps{}); !strings.Contains(refusal, refused.want) {
				t.Errorf("the server's start refused %q, want it to hold %q", refusal, refused.want)
			}
		})
	}
}

// moving is the module list with row, a row of package api by its method and pattern, served as
// operation by module scratch in its place.
func moving(row string, operation routing.Operation[paintInput, paintOutput]) []app.Module {
	return movingTo([]routing.Binding{routing.Bind(operation, paints, routing.Hooks{})}, row)
}

// movingTo is moving with operations bound to handlers and to hooks of the test's own, in the
// place of each row of rows.
func movingTo(bindings []routing.Binding, rows ...string) []app.Module {
	modules := app.Modules()
	whole := modules[0].Build
	modules[0].Build = func(deps api.Deps) app.Built {
		built := whole(deps)
		built.Rows = slices.DeleteFunc(built.Rows, func(route api.Route) bool { return slices.Contains(rows, route.Method()+" "+route.Pattern()) })
		return built
	}
	return append(modules, serving("scratch", bindings...))
}

const (
	revokeAtV1 = "POST /api/v1/machine-logins/{id}/revoke"
	revokeAtV2 = "DELETE /api/v2/machine-logins/{id}"
)

// movedRevoke is the module list with the /api/v2 revoke of a machine login, whose /api/v1 route
// the approve list names, served as an operation.
func movedRevoke() []app.Module {
	return moving(revokeAtV2, paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodDelete, "/machine-logins/{id}"
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Sight: routing.SightOwn, Scope: routing.ScopeDeployment,
			Versions: routing.OnlyV2, IDs: &routing.IDRoute{Reason: "a machine login id"},
		}
		operation.Body = routing.RequestBody{}
	}))
}

// TestAnOperationTakesTheApprovePolicyOfTheRowItReplaces: a frozen /api/v1 route that the approve
// list names admits an approve-only token to its /api/v2 successor, also where that successor is a
// module's operation and no longer a row of package api.
func TestAnOperationTakesTheApprovePolicyOfTheRowItReplaces(t *testing.T) {
	t.Parallel()
	composition := app.Build(movedRevoke(), api.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the moved route: %s", strings.Join(composition.Faults, "; "))
	}
	for _, name := range []string{revokeAtV1, revokeAtV2} {
		index := slices.IndexFunc(composition.Routes, func(route app.ComposedRoute) bool { return route.Key() == name })
		if index < 0 {
			t.Fatalf("the composition holds no %s", name)
		}
		if !composition.Routes[index].Policy().ApproveOnly {
			t.Errorf("%s does not admit an approve-only token, and the approve list names it", name)
		}
	}
}

// TestTheDocumentReadsTheServersPolicyOfAnOperation: the composition over an empty api.Deps, which
// the published document reads, gives an operation the policy that a server holds it to, with what a
// /api/v1 declaration decides for it.
func TestTheDocumentReadsTheServersPolicyOfAnOperation(t *testing.T) {
	t.Parallel()
	composition := app.Build(movedRevoke(), api.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the moved route: %s", strings.Join(composition.Faults, "; "))
	}
	deps := api.Deps{}
	var read api.Policy
	for _, route := range composition.Routes {
		deps.Routes = append(deps.Routes, route.Route)
		if route.Key() == revokeAtV2 {
			read = route.Policy()
		}
	}
	if served := api.ServedOperationPolicy(t, deps, revokeAtV2); !served.ApproveOnly || !reflect.DeepEqual(read, served) {
		t.Errorf("the server holds %s to %+v and the document reads %+v, want one policy, with the approve-only admission", revokeAtV2, served, read)
	}
}

// TestTheServerRefusesAnOperationWhosePolicyItsV1RouteContradicts: a server does not start with an
// operation that states the approve policy or the delegation grant for itself, nor with one that
// cannot take what the /api/v1 route it succeeds gives it, and its refusal names the operation.
func TestTheServerRefusesAnOperationWhosePolicyItsV1RouteContradicts(t *testing.T) {
	t.Parallel()
	const (
		paintsAtV2  = "POST /api/v2/projects/{key}/paints"
		keepAtV2    = "PUT /api/v2/issues/{key}/decisions/{block_id}/state"
		relatedAtV2 = "POST /api/v2/projects/{key}/related-searches"
	)
	stating := func(state func(*routing.Policy)) []app.Module {
		return append(app.Modules(), serving("scratch", routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			state(&operation.Policy)
		}), paints, routing.Hooks{})))
	}
	for _, refused := range []struct {
		why     string
		modules []app.Module
		want    string
	}{
		{"its own approve-only admission", stating(func(policy *routing.Policy) { policy.ApproveOnly = true }),
			paintsAtV2 + ": its policy states ApproveOnly"},
		{"its own approve-only state", stating(func(policy *routing.Policy) { policy.ApproveState = "kept" }),
			paintsAtV2 + ": its policy states ApproveState"},
		{"its own approval-asks mark", stating(func(policy *routing.Policy) { policy.ApproveApprovalAsks = true }),
			paintsAtV2 + ": its policy states ApproveApprovalAsks"},
		{"its own delegation grant", stating(func(policy *routing.Policy) {
			policy.Delegation, policy.DelegationState = routing.DelegationResolve, "resolved"
		}), paintsAtV2 + ": its policy states Delegation; " + paintsAtV2 + ": its policy states DelegationState"},
		{"a delegation read on a write that stores", stating(func(policy *routing.Policy) { policy.DelegationRead = true }),
			paintsAtV2 + " states a computation read but is no POST computation that stores nothing"},
		{"a state of the approve list that its body does not take", moving(keepAtV2, paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Huma.Method, operation.Huma.Path = http.MethodPut, "/issues/{key}/decisions/{block_id}/state"
			operation.Policy.ProjectOf, operation.Policy.Versions = routing.ProjectPathIssue, routing.OnlyV2
			operation.Policy.IDs = &routing.IDRoute{Reason: "a decision's block id"}
		})), "names the state kept, and its successor " + keepAtV2 + " takes no state"},
		{"a delegation read that the /api/v1 route it succeeds must declare", moving(relatedAtV2, paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Huma.Path = "/projects/{key}/related-searches"
			operation.Policy.Kind, operation.Policy.DelegationRead, operation.Policy.Versions = routing.KindComputation, true, routing.OnlyV2
		})), relatedAtV2 + " states a computation read that the /api/v1 route file answering for it must declare"},
	} {
		t.Run(refused.why, func(t *testing.T) {
			if refusal := apptest.StartRefusal(t, refused.modules, api.Deps{}); !strings.Contains(refusal, refused.want) {
				t.Errorf("the server's start refused %q, want it to hold %q", refusal, refused.want)
			}
		})
	}
}

// TestTheServerRefusesAModuleDefaultThatOnlyAnOperationStates: a server does not start with a module
// whose set decides for its operations who may call them or what they read and write, and its
// refusal names the module and each such field. A default that a set may give starts.
func TestTheServerRefusesAModuleDefaultThatOnlyAnOperationStates(t *testing.T) {
	t.Parallel()
	with := func(defaults routing.Policy) []app.Module {
		operation := paintOperation(nil)
		return append(app.Modules(), serving("scratch", routing.Bind(routing.Declare(routing.NewSet("scratch", defaults), operation), paints, routing.Hooks{
			Project: func(context.Context, *http.Request) (string, bool, error) { return "", false, nil },
		})))
	}
	refusal := apptest.StartRefusal(t, with(routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Scope: routing.ScopeProject, CallerIntrospection: true,
		ResultsScope: true, ApproveOnly: true, Judge: &routing.JudgeAdmission{}, DeploysScope: true, Delegation: routing.DelegationResolve,
		DelegationRead: true, VariesOnAsks: true,
	}), api.Deps{})
	for _, field := range []string{"Caller", "Sight", "Scope", "CallerIntrospection", "ResultsScope", "ApproveOnly", "Judge", "DeploysScope", "Delegation", "DelegationRead"} {
		if want := "module scratch: its default policy sets " + field + ", which only a route's own declaration states"; !strings.Contains(refusal, want) {
			t.Errorf("the server's start refused %q, want it to hold %q", refusal, want)
		}
	}
	if strings.Contains(refusal, "sets VariesOnAsks") {
		t.Errorf("the server's start refused VariesOnAsks, which a set may give: %q", refusal)
	}
	if refusal := apptest.StartRefusal(t, with(routing.Policy{VariesOnAsks: true}), api.Deps{}); refusal != "" {
		t.Errorf("a server with a set that gives only VariesOnAsks refused to start: %q", refusal)
	}
}

// TestAnOperationsProjectCheckReadsItsProjectHook: the project check of a composed operation reads
// the project and its privacy from the binding's Project hook. A session whose credential names one
// project writes to that project and to a public one, and is refused a private one and a path that
// names nothing.
func TestAnOperationsProjectCheckReadsItsProjectHook(t *testing.T) {
	t.Parallel()
	rig := api.NewOperationRig(t)
	for _, write := range []struct {
		project string
		private bool
		runs    bool
	}{
		{"BRK", true, true},
		{"SEEN", false, true},
		{"HIDDEN", true, false},
		{"", false, false},
	} {
		asked := 0
		route := composedAt(t, routing.Bind(paintOperation(nil), paints, routing.Hooks{
			Project: func(context.Context, *http.Request) (string, bool, error) {
				asked++
				return write.project, write.private, nil
			},
		}))
		ran := false
		response := rig.Send(t, route, func(w http.ResponseWriter, _ *http.Request) {
			ran = true
			w.WriteHeader(http.StatusOK)
		}, "/api/v2/projects/NOWHERE/paints", paint{Colour: "red"})
		if asked != 1 {
			t.Errorf("project %q, private %t: the project check asked the hook %d times, want once", write.project, write.private, asked)
		}
		if ran != write.runs || !write.runs && (response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"PROJECT_SCOPE"`)) {
			t.Errorf("project %q, private %t: the write ran %t and answered %d %s, want it to run %t, and 403 PROJECT_SCOPE where it does not",
				write.project, write.private, ran, response.Code, response.Body.String(), write.runs)
		}
	}
}

// TestAnOperationsDocumentCheckReadsItsDocumentOwnerHook: the hidden-document check of a composed
// operation reads the document's project from the binding's DocumentOwner hook, and answers a
// document of a project the caller does not see as one that does not exist.
func TestAnOperationsDocumentCheckReadsItsDocumentOwnerHook(t *testing.T) {
	t.Parallel()
	rig := api.NewOperationRig(t)
	for project, status := range map[string]int{"SEEN": http.StatusOK, "": http.StatusOK, "HIDDEN": http.StatusNotFound} {
		read := paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Huma.Method, operation.Huma.Path = http.MethodGet, "/scratch/artifacts/{id}/paint"
			operation.Policy = routing.Policy{
				Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightUntilPrivate,
				Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
				IDs:  &routing.IDRoute{Reason: "a painted document's id"},
			}
			operation.Body = routing.RequestBody{}
		})
		route := composedAt(t, routing.Bind(read, paints, routing.Hooks{
			DocumentOwner: func(context.Context, *http.Request) (string, bool, error) { return project, project == "HIDDEN", nil },
		}))
		response := rig.Send(t, route, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
			"/api/v2/scratch/artifacts/0c0f8f1e-55a7-4d8e-9a53-0d6a4c7d9b10/paint", nil)
		if response.Code != status {
			t.Errorf("a document of project %q answered %d %s, want %d", project, response.Code, response.Body.String(), status)
		}
	}
}

// TestAnOperationsShortIDIsResolvedByItsIDHook: a composed operation that takes an id written short
// resolves it through the binding's ID hook, which gets the path's hole and the prefix; the handler
// reads the whole id, and a prefix the hook finds nothing for answers the route's own 404.
func TestAnOperationsShortIDIsResolvedByItsIDHook(t *testing.T) {
	t.Parallel()
	const prefix, whole = "0c0f8f1e", "0c0f8f1e-55a7-4d8e-9a53-0d6a4c7d9b10"
	rig := api.NewOperationRig(t)
	read := paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodGet, "/paints/{id}"
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment,
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
			IDs:  &routing.IDRoute{Kind: "paint", NotFound: apicode.NotFound},
		}
		operation.Body = routing.RequestBody{}
	})
	route := composedAt(t, routing.Bind(read, paints, routing.Hooks{
		ID: func(_ context.Context, _ *http.Request, hole, written string) (string, error) {
			if hole == "id" && written == prefix {
				return whole, nil
			}
			return "", nil
		},
	}))
	var seen string
	handler := func(w http.ResponseWriter, r *http.Request) {
		seen = r.PathValue("id")
		w.WriteHeader(http.StatusOK)
	}
	if response := rig.Send(t, route, handler, "/api/v2/paints/"+prefix, nil); response.Code != http.StatusOK || seen != whole {
		t.Errorf("the short id %s answered %d %s and its handler read %q, want 200 and %s", prefix, response.Code, response.Body.String(), seen, whole)
	}
	if response := rig.Send(t, route, handler, "/api/v2/paints/deadbeef", nil); response.Code != http.StatusNotFound {
		t.Errorf("a short id the hook finds nothing for answered %d %s, want 404", response.Code, response.Body.String())
	}
}

// served is a server with deps over the module list and bindings, operations of module scratch.
func served(t *testing.T, deps api.Deps, bindings ...routing.Binding) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	testcleanup.Add(t, app.Build(append(app.Modules(), serving("scratch", bindings...)), deps).Mount(mux, t.Context()).Wait)
	return mux
}

// TestAGoingRunReachesTheOperationsOfAModule: a write and a read that a going run may call answer
// the run from the operation that serves them, behind that operation's layers: the run's person
// reaches the handler for a project it sees, and is refused somebody else's private one.
func TestAGoingRunReachesTheOperationsOfAModule(t *testing.T) {
	t.Parallel()
	rig := api.NewOperationRig(t)
	for _, called := range []struct {
		method, path, body    string
		policy                routing.Policy
		seen, hidden, refusal string
	}{
		{
			method: http.MethodPatch, path: "/issues/{key}", body: `{"colour":"red"}`,
			policy: routing.Policy{Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue},
			seen:   "/api/v2/issues/SEEN-1", hidden: "/api/v2/issues/HIDDEN-1", refusal: "ISSUE_NOT_FOUND",
		},
		{
			method: http.MethodGet, path: "/projects/{key}/architecture",
			policy: routing.Policy{
				Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}, ProjectOf: routing.ProjectPathProject,
			},
			seen: "/api/v2/projects/SEEN/architecture", hidden: "/api/v2/projects/HIDDEN/architecture", refusal: "PROJECT_NOT_FOUND",
		},
	} {
		t.Run(called.method+" "+called.path, func(t *testing.T) {
			operation := paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
				operation.Huma.Method, operation.Huma.Path = called.method, called.path
				operation.Policy = called.policy
				operation.Policy.Caller = routing.Caller{Kind: routing.CallerSignedIn}
				operation.Policy.Sight, operation.Policy.Versions = routing.SightPath, routing.OnlyV2
				if called.body == "" {
					operation.Body = routing.RequestBody{}
				}
			})
			ran := 0
			background := app.Build(movingTo([]routing.Binding{routing.Bind(operation, func(context.Context, *paintInput) (*paintOutput, error) {
				ran++
				return &paintOutput{Status: http.StatusOK, Body: paint{Colour: "red"}}, nil
			}, routing.Hooks{
				Project: func(context.Context, *http.Request) (string, bool, error) { return "SEEN", false, nil },
			})}, called.method+" /api/v2"+called.path), rig.Deps()).Mount(http.NewServeMux(), t.Context())
			testcleanup.Add(t, background.Wait)
			run := api.NewGoingRun(t, background)
			if answer := run.Call(t.Context(), called.method, called.seen, called.body); answer.Status != http.StatusOK || ran != 1 || !strings.Contains(string(answer.Body), `"colour":"red"`) {
				t.Errorf("the run's call of %s answered %d %s and ran the handler %d times, want 200, the handler's answer and one run", called.seen, answer.Status, answer.Body, ran)
			}
			ran = 0
			if answer := run.Call(t.Context(), called.method, called.hidden, called.body); answer.Status != http.StatusNotFound || ran != 0 || !strings.Contains(string(answer.Body), `"`+called.refusal+`"`) {
				t.Errorf("the run's call of %s answered %d %s and ran the handler %d times, want 404 %s and no run", called.hidden, answer.Status, answer.Body, ran, called.refusal)
			}
		})
	}
}

// TestAGoingToolsRowNamesTheOperationThatServesItsRoute moves each route that a row of the going
// table names by package api's own declaration to a module. With the row left as it is, the server
// does not start, and its refusal says what the row has to name. With the operation's reference in
// the row, both catalogues are the ones a server answers that serves the route as a row. With both
// routes moved and both rows naming operations, each test that reads the going table passes too.
//
//nolint:paralleltest // it changes rows of the going table (NameOperationInGoingTable), which every server of the package reads as it starts.
func TestAGoingToolsRowNamesTheOperationThatServesItsRoute(t *testing.T) {
	rig := api.NewOperationRig(t)
	catalogues := func(t *testing.T, modules []app.Module) string {
		t.Helper()
		mux := http.NewServeMux()
		testcleanup.Add(t, app.Build(modules, rig.Deps()).Mount(mux, t.Context()).Wait)
		var read strings.Builder
		for _, path := range []string{"/api/v1/going/catalogue", "/api/v2/going-actions"} {
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, rig.Request(t, http.MethodGet, path, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("%s answered %d %s, want 200", path, response.Code, response.Body)
			}
			read.WriteString(response.Body.String())
		}
		return read.String()
	}
	today := catalogues(t, app.Modules())
	var bindings []routing.Binding
	var rows []string
	for _, moved := range []struct {
		path, row string
		policy    routing.Policy
	}{
		{"/issues/{key}/result-carries", "dispatch_result: its row 2", routing.Policy{ProjectOf: routing.ProjectPathIssue}},
		{"/artifacts/{id}/restores", "dispatch_artifact_restore: its row 1",
			routing.Policy{ProjectOf: routing.ProjectPathArtifact, IDs: &routing.IDRoute{Reason: "a document id"}}},
	} {
		atV1, atV2 := "POST /api/v1"+moved.path, "POST /api/v2"+moved.path
		binding := routing.Bind(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
			operation.Huma.Path = moved.path
			operation.Policy = moved.policy
			operation.Policy.Caller, operation.Policy.Sight = routing.Caller{Kind: routing.CallerSignedIn}, routing.SightPath
			operation.Policy.Scope = routing.ScopeProject
		}), paints, routing.Hooks{
			Project: func(context.Context, *http.Request) (string, bool, error) { return "SEEN", false, nil },
		})
		bindings, rows = append(bindings, binding), append(rows, atV1, atV2)
		t.Run(moved.path, func(t *testing.T) {
			if !strings.Contains(today, `"/api/v1`+moved.path+`"`) || !strings.Contains(today, `"/api/v2`+moved.path+`"`) {
				t.Fatal("the catalogues do not name the route, so its move proves nothing")
			}
			modules := func() []app.Module { return movingTo([]routing.Binding{binding}, atV1, atV2) }
			want := moved.row + " names the row of package api that " + atV1 + ", an operation of module scratch, replaces: give the row that operation's reference"
			if refusal := apptest.StartRefusal(t, modules(), api.Deps{}); !strings.Contains(refusal, want) {
				t.Errorf("with the row left as it is the server's start refused %q, want it to hold %q", refusal, want)
			}
			api.NameOperationInGoingTable(t, atV1, binding.Facts())
			if got := catalogues(t, modules()); got != today {
				t.Errorf("with the operation's reference in the row the catalogues are\n%s\nwant\n%s", got, today)
			}
		})
	}
	t.Run("both routes", func(t *testing.T) {
		for _, binding := range bindings {
			api.NameOperationInGoingTable(t, "POST /api/v1"+binding.Facts().Huma.Path, binding.Facts())
		}
		composition := app.Build(movingTo(bindings, rows...), api.Deps{})
		if len(composition.Faults) > 0 {
			t.Fatalf("the composition refused the moved routes: %s", strings.Join(composition.Faults, "; "))
		}
		routes := make([]api.Route, len(composition.Routes))
		for index, route := range composition.Routes {
			routes[index] = route.Route
		}
		for name, holds := range map[string]func(*testing.T, []api.Route){
			"TestTheCatalogueIsTheDispatchToolsThatWrite":                       api.TheCatalogueIsTheDispatchToolsThatWrite,
			"TestEveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument":   api.EveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument,
			"TestAGoingActionTheCatalogueDoesNotHoldIsRefusedWithNoRequestMade": api.AGoingActionTheCatalogueDoesNotHoldIsRefusedWithNoRequestMade,
			"TestAGoingResultCallNamingAProjectFillsNoRoute":                    api.AGoingResultCallNamingAProjectFillsNoRoute,
			"TestAGoingCarryUsesOnlyTheDedicatedRoute":                          api.AGoingCarryUsesOnlyTheDedicatedRoute,
			"TestAGoingCallerNamesItsRunOnEveryWriteItMakes":                    api.AGoingCallerNamesItsRunOnEveryWriteItMakes,
			"TestAGoingCallerSendsTheDeleteCountOnlyAsTheWritesOwn":             api.AGoingCallerSendsTheDeleteCountOnlyAsTheWritesOwn,
			"TestAGoingRelationOutsideBothEdgeFamiliesFails":                    api.AGoingRelationOutsideBothEdgeFamiliesFails,
			"TestTheV2GoingTableIsTheSuccessorsOfTheV1Table":                    api.TheV2GoingTableIsTheSuccessorsOfTheV1Table,
			"TestGoingRegistryFollowsLiveToolSpec":                              api.GoingRegistryFollowsLiveToolSpec,
			"TestGoingCandidateBindingsAreMountedReads":                         api.GoingCandidateBindingsAreMountedReads,
		} {
			t.Run(name, func(t *testing.T) { holds(t, routes) })
		}
	})
}

// TestAnOperationsChainRefusesAPrivateProjectItsHookNames: a session whose credential names BRK
// reaches a public project through an operation's chain and is refused a private one, and the
// binding's Project hook alone says which the path names. The same project, named public by the
// hook, is written to.
func TestAnOperationsChainRefusesAPrivateProjectItsHookNames(t *testing.T) {
	t.Parallel()
	rig := api.NewOperationRig(t)
	private, ran := false, 0
	server := served(t, rig.Deps(), routing.Bind(paintOperation(nil), func(context.Context, *paintInput) (*paintOutput, error) {
		ran++
		return &paintOutput{Status: http.StatusOK, Body: paint{Colour: "red"}}, nil
	}, routing.Hooks{
		Project: func(context.Context, *http.Request) (string, bool, error) { return "HIDDEN", private, nil },
	}))
	for _, private = range []bool{false, true} {
		ran = 0
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/HIDDEN/paints", paint{Colour: "red"}))
		if private && (ran != 0 || response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"PROJECT_SCOPE"`)) {
			t.Errorf("the project the hook names private answered %d %s and ran the handler %d times, want 403 PROJECT_SCOPE and no run",
				response.Code, response.Body.String(), ran)
		}
		if !private && (ran != 1 || response.Code != http.StatusOK) {
			t.Errorf("the project the hook names public answered %d %s and ran the handler %d times, want 200 and one run",
				response.Code, response.Body.String(), ran)
		}
	}
}

// TestATypedWriteNamesItsRecipientsAsARowDoes: a typed write, whose answer Huma writes, answers the
// bytes and the headers that the same write answers through WriteJSON, its write_recipients
// included, sent alone, sent with an Idempotency-Key, and replayed from that key.
func TestATypedWriteNamesItsRecipientsAsARowDoes(t *testing.T) {
	t.Parallel()
	rig := api.NewOperationRig(t)
	hooks := routing.Hooks{Project: func(context.Context, *http.Request) (string, bool, error) { return "BRK", false, nil }}
	answer := paint{Colour: "red & <blue>"}
	typed := routing.Bind(paintOperation(nil), func(context.Context, *paintInput) (*paintOutput, error) {
		return &paintOutput{Status: http.StatusCreated, Body: answer}, nil
	}, hooks)
	written := routing.BindHandler(routing.Generated(paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
		operation.Huma.Path = "/projects/{key}/varnishes"
	})), func(w http.ResponseWriter, _ *http.Request) { api.WriteJSON(w, http.StatusCreated, answer) }, hooks)
	server := served(t, rig.Deps(), typed, written)
	for _, sent := range []struct{ why, key string }{{"alone", ""}, {"with a key", "a-key"}, {"replayed", "a-key"}} {
		answers := map[string]*httptest.ResponseRecorder{}
		for _, noun := range []string{"paints", "varnishes"} {
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+noun, paint{Colour: "red"})
			if sent.key != "" {
				request.Header.Set("Idempotency-Key", sent.key+"-"+noun)
			}
			answers[noun] = httptest.NewRecorder()
			server.ServeHTTP(answers[noun], request)
			// A caller's key names one write, so each noun has its own, which its answer gives back.
			header := answers[noun].Header()
			if echoed := header.Get("Idempotency-Key"); echoed != request.Header.Get("Idempotency-Key") {
				t.Errorf("sent %s, the write of %s gives back the key %q, want %q", sent.why, noun, echoed, request.Header.Get("Idempotency-Key"))
			}
			header.Del("Idempotency-Key")
		}
		got, want := answers["paints"], answers["varnishes"]
		if want.Code != http.StatusCreated || !strings.Contains(want.Body.String(), `"write_recipients":`) ||
			(want.Header().Get("Idempotency-Replayed") == "?1") != (sent.why == "replayed") {
			t.Fatalf("sent %s, the write through WriteJSON answered %d %v %s, want 201 naming its recipients", sent.why, want.Code, want.Header(), want.Body.String())
		}
		if got.Code != want.Code || got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
			t.Errorf("sent %s, the typed write answered %d %v %s, and the write through WriteJSON %d %v %s",
				sent.why, got.Code, got.Header(), got.Body.String(), want.Code, want.Header(), want.Body.String())
		}
	}
}

// TestTheCompositionAsksForTheHooksThatAPolicyReads: an operation needs a hook only where a layer of
// its policy reads one, so a binding that gives none is refused there and no nil hook is reached at
// a request.
func TestTheCompositionAsksForTheHooksThatAPolicyReads(t *testing.T) {
	t.Parallel()
	read := func(sight routing.SightClass, ids *routing.IDRoute) routing.Policy {
		return routing.Policy{Sight: sight, IDs: ids, Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}}
	}
	for _, needing := range []struct {
		why, method, path string
		policy            routing.Policy
		want              routing.HookNeeds
	}{
		{"a write to a project", http.MethodPost, "/projects/{key}/paints", routing.Policy{Scope: routing.ScopeProject, Sight: routing.SightPath}, routing.HookNeeds{Project: true}},
		{"a write to the deployment", http.MethodPost, "/paints", routing.Policy{Scope: routing.ScopeDeployment, Sight: routing.SightOwn}, routing.HookNeeds{}},
		{"a read of a document no statement holds yet", http.MethodGet, "/scratch/artifacts/{id}", read(routing.SightUntilPrivate, &routing.IDRoute{Reason: "a document id"}), routing.HookNeeds{DocumentOwner: true}},
		{"a read of a document its sight class holds", http.MethodGet, "/scratch/artifacts/{id}", read(routing.SightPath, &routing.IDRoute{Reason: "a document id"}), routing.HookNeeds{}},
		{"an id written short", http.MethodGet, "/paints/{id}", read(routing.SightDeployment, &routing.IDRoute{Kind: "paint"}), routing.HookNeeds{ID: true}},
		{"a block id written short", http.MethodGet, "/paints/{id}/blocks/{block_id}", read(routing.SightDeployment, &routing.IDRoute{Blocks: true}), routing.HookNeeds{ID: true}},
		{"an id taken whole", http.MethodGet, "/paints/{id}", read(routing.SightDeployment, &routing.IDRoute{Reason: "a paint id"}), routing.HookNeeds{}},
	} {
		facts := routing.OperationFacts{Huma: huma.Operation{Method: needing.method, Path: needing.path}, Policy: needing.policy}
		if got := api.OperationNeeds(facts); got != needing.want {
			t.Errorf("%s needs %+v, want %+v", needing.why, got, needing.want)
		}
	}
}
