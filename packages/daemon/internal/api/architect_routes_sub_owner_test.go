package api

import (
	"go/ast"
	"go/constant"
	"go/types"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// architectRoute is one route of the server's table (server.routes) whose handler reaches
// architectGrant, as the type-checked source shows it: its pattern, and the wire name of each field
// of the request its handler decodes (readBody) that the request type names without omitempty.
type architectRoute struct {
	pattern string
	fields  []string
}

// subOwnerExceptions are the routes of the walk that do not answer a sub-owner's grant 403
// ARCHITECT_REQUIRED, each with the code it answers instead. POST /legion/v1/phase/backward is a
// tree's architect's and a phase worker's: it hands the architect's grant to architectGrant
// (architectForIssue) and every other grant to phaseWorkerGrant, and a sub-owner is no phase worker
// (isPhaseWorker: claim.IsRole refuses claim.RoleSubOwner), so it answers 403
// PHASE_WORKER_REQUIRED. A tree's architect is not the only role that may call it, so the rule of
// the routes a tree's architect alone may call does not bind it.
var subOwnerExceptions = map[string]string{
	"POST /legion/v1/phase/backward": "PHASE_WORKER_REQUIRED",
}

// No route of a tree's architect takes a sub-owner's grant (dispatch://INFRA-6502/spec#b-r-not-architect).
// The routes are read from the code, not listed: each route of the server's table whose handler
// reaches architectGrant (through architectForIssue, architectOfRecord, planOwner, childOfTree or
// any other function of this package), found by a walk of this package's type-checked source from
// the handler the table names, so a route added later whose handler reaches architectGrant is in
// the walk with no edit of this test. Each such route is sent a sub-owner's grant (role sub-owner,
// the agent sub-owner-f's claim token, on the tree's root LEGION-208) in a body built from the
// request type its handler decodes: each field that type names without omitempty, from the value
// its wire name takes here. Each answers 403 ARCHITECT_REQUIRED, but for the exceptions
// (subOwnerExceptions), each held to its own code, and nothing is applied or written to Dispatch.
// A field of a route's request this test has no value for fails the test, naming it.
//
// The fault is a route of a tree's architect that a sub-owner's grant passes. The control is
// release_children (waveRelease) taking any grant: its grant redeemed (s.redeem) and its
// architectGrant call behind `if false`, which keeps the route in the walk; its row then fails,
// answered past the grant check (404 ISSUE_NOT_FOUND for the child Dispatch does not hold).
func TestEveryArchitectRouteRefusesASubOwnersGrant(t *testing.T) {
	routes := architectGuardedRoutes(t)
	patterns := make([]string, len(routes))
	for i, route := range routes {
		patterns[i] = route.pattern
	}
	t.Logf("the routes whose handler reaches architectGrant: %q", patterns)
	if !slices.Contains(patterns, "POST /legion/v1/signoff") || !slices.Contains(patterns, "POST /legion/v1/plans/register") {
		t.Fatalf("the walk found %q, without sign_off or register_plan, which each reach architectGrant: the reading of the source is broken, and a walk of nothing passes nothing", patterns)
	}
	for exception := range subOwnerExceptions {
		if !slices.Contains(patterns, exception) {
			t.Errorf("the exception %s is no route the walk finds: take it out of subOwnerExceptions", exception)
		}
	}

	h, facts, statuses := newArchitectHarness(t, nil, nil)
	seedTree(t, h, "LEGION-208", "LEGION-209")
	subOwner := newSubOwnerClaim(t, h, "LEGION-208", "sub-owner-f")
	for _, route := range routes {
		t.Run(route.pattern, func(t *testing.T) {
			values := map[string]any{
				"grantId":    subOwner.grant(t),
				"issue":      "LEGION-208",
				"issues":     []string{"LEGION-209"},
				"artifactId": "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
				"version":    1,
				"task":       "f",
				"to":         "planning",
				"reason":     "the sub-owner of task f calls a route of a tree's architect",
				"decision":   "retry",
			}
			body := map[string]any{}
			for _, field := range route.fields {
				value, known := values[field]
				if !known {
					t.Fatalf("the request of %s names the field %s, which this test gives no value: add one to values", route.pattern, field)
				}
				body[field] = value
			}
			method, path, _ := strings.Cut(route.pattern, " ")
			code, excepted := subOwnerExceptions[route.pattern]
			if !excepted {
				code = "ARCHITECT_REQUIRED"
			}
			refused(t, h.request(method, path, body, nil), http.StatusForbidden, code)
		})
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Errorf("a sub-owner's calls of the architect's routes applied the facts %#v, want none", got)
	}
	if len(statuses.writes) != 0 || len(statuses.taken) != 0 {
		t.Errorf("a sub-owner's calls of the architect's routes wrote %+v and %q to Dispatch, want nothing", statuses.writes, statuses.taken)
	}
}

// newSubOwnerClaim launches and registers the claim of a task's sub-owner on issue, the root of its
// own tree: an agent of its own, named agent, whose claim is role sub-owner (claim.RoleSubOwner,
// claim.AgentToken), as a live claim of a role is (newLiveClaim).
func newSubOwnerClaim(t *testing.T, h *harness, issue string, agent claim.Agent) liveClaim {
	t.Helper()
	token, err := claim.AgentToken(testProject, issue, agent)
	if err != nil {
		t.Fatalf("the token of %s: %v", agent, err)
	}
	boot := h.launchAs(issue, issue, token, claim.RoleSubOwner)
	session := "ses_" + string(agent) + "_" + issue
	return liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: issue, issue: issue}
}

// architectGuardedRoutes is each route of the server's table (server.routes) whose handler reaches
// architectGrant, in the table's order, read from this package's type-checked non-test source. A
// handler reaches a function when the handler's expression in the table, or a function it reaches,
// names it: a call, a method value or a function value, of this package. Each such route's request
// is the type its reached functions decode (the third argument of readBody), and the test fails
// where they decode none or several.
func architectGuardedRoutes(t *testing.T) []architectRoute {
	t.Helper()
	census := loadPackageCensus(t)
	grantCheck := census.serverMethod(t, "architectGrant")
	readBody := census.serverMethod(t, "readBody")
	table := census.funcs[census.serverMethod(t, "routes")]
	var routes []architectRoute
	found := 0
	ast.Inspect(table.decl.Body, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok || len(literal.Elts) != 2 || !isRouteType(table.info.TypeOf(literal)) {
			return true
		}
		found++
		value := table.info.Types[literal.Elts[0]].Value
		if value == nil || value.Kind() != constant.String {
			t.Fatalf("%s: a route of the table whose pattern is no string constant", census.fset.Position(literal.Pos()))
		}
		pattern := constant.StringVal(value)
		reached := census.reach(table.info, literal.Elts[1])
		if !reached[grantCheck] {
			return false
		}
		var requests []types.Type
		for fn := range reached {
			declared := census.funcs[fn]
			ast.Inspect(declared.decl.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 4 {
					if callee := typeutil.StaticCallee(declared.info, call); callee != nil && callee.Origin() == readBody {
						request := declared.info.TypeOf(call.Args[2])
						if !slices.ContainsFunc(requests, func(seen types.Type) bool { return types.Identical(seen, request) }) {
							requests = append(requests, request)
						}
					}
				}
				return true
			})
		}
		if len(requests) != 1 {
			t.Fatalf("the handler of %s reaches architectGrant and decodes the requests %v, want one", pattern, requests)
		}
		routes = append(routes, architectRoute{pattern: pattern, fields: requiredFields(t, pattern, requests[0])})
		return false
	})
	if found == 0 {
		t.Fatal("server.routes holds no route literal the walk can read")
	}
	return routes
}

// requiredFields is the wire name of each field of the struct request points to that its JSON tag
// names without omitempty, in the struct's order.
func requiredFields(t *testing.T, pattern string, request types.Type) []string {
	t.Helper()
	pointer, ok := request.(*types.Pointer)
	if !ok {
		t.Fatalf("the handler of %s decodes into %s, no pointer to a struct", pattern, request)
	}
	fields, ok := pointer.Elem().Underlying().(*types.Struct)
	if !ok {
		t.Fatalf("the handler of %s decodes into %s, no pointer to a struct", pattern, request)
	}
	var names []string
	for i := range fields.NumFields() {
		name, options, _ := strings.Cut(reflect.StructTag(fields.Tag(i)).Get("json"), ",")
		if name == "" || name == "-" || slices.Contains(strings.Split(options, ","), "omitempty") {
			continue
		}
		names = append(names, name)
	}
	return names
}

// isRouteType is whether typ is this package's route, the element of server.routes' table.
func isRouteType(typ types.Type) bool {
	named, ok := types.Unalias(typ).(*types.Named)
	return ok && named.Obj().Name() == "route" && named.Obj().Pkg() != nil && strings.HasSuffix(named.Obj().Pkg().Path(), "/internal/api")
}

// loadPackageCensus type-checks this package from its non-test source, every function of it.
func loadPackageCensus(t *testing.T) codeCensus {
	t.Helper()
	config := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  ".",
	}
	pkgs, err := packages.Load(config, ".")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 || len(pkgs) != 1 {
		t.Fatal("the walk could not type-check the source it reads")
	}
	pkg := pkgs[0]
	census := codeCensus{fset: pkg.Fset, funcs: map[*types.Func]censusFunc{}}
	for _, file := range pkg.Syntax {
		if strings.HasSuffix(filepath.Base(pkg.Fset.Position(file.Pos()).Filename), "_test.go") {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			object, ok := pkg.TypesInfo.Defs[fn.Name].(*types.Func)
			if !ok {
				t.Fatalf("%s: %s declares no function the type checker knows", pkg.Fset.Position(fn.Pos()), fn.Name.Name)
			}
			census.funcs[object] = censusFunc{decl: fn, info: pkg.TypesInfo}
		}
	}
	return census
}

// serverMethod is the method name of this package's server, and fails where the census holds none.
func (c codeCensus) serverMethod(t *testing.T, name string) *types.Func {
	t.Helper()
	for object := range c.funcs {
		recv := object.Signature().Recv()
		if recv == nil || object.Name() != name {
			continue
		}
		typ := recv.Type()
		if pointer, ok := typ.(*types.Pointer); ok {
			typ = pointer.Elem()
		}
		if named, ok := types.Unalias(typ).(*types.Named); ok && named.Obj().Name() == "server" {
			return object
		}
	}
	t.Fatalf("no method %s of server", name)
	return nil
}

// reach is each function of the census that from, read with info, names, and each function those
// name in turn: a call, a method value or a function value. A method of an interface is no function
// of the census, so it is not followed.
func (c codeCensus) reach(info *types.Info, from ast.Node) map[*types.Func]bool {
	reached := map[*types.Func]bool{}
	var queue []*types.Func
	visit := func(info *types.Info, node ast.Node) {
		ast.Inspect(node, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			if fn, ok := info.Uses[ident].(*types.Func); ok {
				if fn = fn.Origin(); !reached[fn] {
					if _, local := c.funcs[fn]; local {
						reached[fn] = true
						queue = append(queue, fn)
					}
				}
			}
			return true
		})
	}
	visit(info, from)
	for len(queue) > 0 {
		fn := c.funcs[queue[0]]
		queue = queue[1:]
		visit(fn.info, fn.decl.Body)
	}
	return reached
}
