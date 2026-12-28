package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
	composed, faults := app.Compose(append(app.Modules(), serving("scratch", binding)), api.Deps{})
	if len(faults) > 0 {
		t.Fatalf("the composition refused the operation: %s", strings.Join(faults, "; "))
	}
	ref := binding.Facts().Ref
	for _, route := range composed {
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
	}), paints, routing.Hooks{})
	composed, faults := app.Compose(append(app.Modules(), serving("scratch", both, onlyV2)), api.Deps{})
	if len(faults) > 0 {
		t.Fatalf("the composition refused the operations: %s", strings.Join(faults, "; "))
	}
	var held []string
	refs := map[api.RouteRef]bool{}
	for _, route := range composed {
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

// TestAnOperationTakesTheApprovePolicyOfTheRowItReplaces: a frozen /api/v1 route that the approve
// list names admits an approve-only token to its /api/v2 successor, also where that successor is a
// module's operation and no longer a row of package api.
func TestAnOperationTakesTheApprovePolicyOfTheRowItReplaces(t *testing.T) {
	t.Parallel()
	const frozen, moved = "POST /api/v1/machine-logins/{id}/revoke", "DELETE /api/v2/machine-logins/{id}"
	modules := app.Modules()
	whole := modules[0].Build
	modules[0].Build = func(deps api.Deps) app.Built {
		built := whole(deps)
		built.Rows = slices.DeleteFunc(built.Rows, func(route api.Route) bool { return route.Method()+" "+route.Pattern() == moved })
		return built
	}
	revoke := paintOperation(func(operation *routing.Operation[paintInput, paintOutput]) {
		operation.Huma.Method, operation.Huma.Path = http.MethodDelete, "/machine-logins/{id}"
		operation.Policy = routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Sight: routing.SightOwn, Scope: routing.ScopeDeployment,
			Versions: routing.OnlyV2, IDs: &routing.IDRoute{Reason: "a machine login id"},
		}
		operation.Body = routing.RequestBody{}
	})
	composed, faults := app.Compose(append(modules, serving("scratch", routing.Bind(revoke, paints, routing.Hooks{}))), api.Deps{})
	if len(faults) > 0 {
		t.Fatalf("the composition refused the moved route: %s", strings.Join(faults, "; "))
	}
	for _, name := range []string{frozen, moved} {
		index := slices.IndexFunc(composed, func(route app.ComposedRoute) bool { return route.Key() == name })
		if index < 0 {
			t.Fatalf("the composition holds no %s", name)
		}
		if !composed[index].Policy().ApproveOnly {
			t.Errorf("%s does not admit an approve-only token, and the approve list names it", name)
		}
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
