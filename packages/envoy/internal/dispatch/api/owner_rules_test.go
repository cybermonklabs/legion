package api

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAnUndeclaredOwnerRuleIsRefused: a route's handler runs under the owner rules its declaration
// names (withRouteOwnerRules), so a handler that reads as the owner under a rule its route does not
// name is refused store.ErrOwnerRuleNotNamed before the read runs, and the same handler under a
// route that names the rule runs it. Each made-up row is served through the server's own chain
// (routeHandler), as register mounts a row.
func TestAnUndeclaredOwnerRuleIsRefused(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const rule store.OwnerRule = "made-up-owner-read"
	var runs atomic.Int32
	mux := http.NewServeMux()
	answers := map[string]error{}
	for _, row := range []struct {
		pattern string
		rules   []store.OwnerRule
	}{
		{"/owner-rule-unnamed", nil},
		{"/owner-rule-named", []store.OwnerRule{rule}},
	} {
		made := madeUpRow()
		made.Versions, made.Pattern, made.OwnerRules = onlyV2, row.pattern, row.rules
		made.Handler = func(w http.ResponseWriter, r *http.Request) {
			err := pgx.BeginFunc(r.Context(), database.Pool, func(tx pgx.Tx) error {
				return store.AsOwner(r.Context(), tx, rule, func(pgx.Tx) error {
					runs.Add(1)
					return nil
				})
			})
			answers[row.pattern] = err
			w.WriteHeader(http.StatusNoContent)
		}
		for _, route := range mountRow(made) {
			mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
		}
	}

	if response := dispatchRequest(t, mux, http.MethodGet, "/api/v2/owner-rule-unnamed", nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("the route that names no rule answered %d %s, want its handler's 204", response.Code, response.Body)
	}
	if err := answers["/owner-rule-unnamed"]; !errors.Is(err, store.ErrOwnerRuleNotNamed) || runs.Load() != 0 {
		t.Fatalf("an owner read under a rule its route does not name answered %v and ran %d times, want store.ErrOwnerRuleNotNamed before it ran", err, runs.Load())
	}
	if response := dispatchRequest(t, mux, http.MethodGet, "/api/v2/owner-rule-named", nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("the route that names the rule answered %d %s, want its handler's 204", response.Code, response.Body)
	}
	if err := answers["/owner-rule-named"]; err != nil || runs.Load() != 1 {
		t.Fatalf("an owner read under a rule its route names answered %v and ran %d times, want it run once", err, runs.Load())
	}
}

// TestOwnerReadsAreTheListedRules: every call of store.AsOwner, store.AsOwnerIn or
// store.QueueAsOwner in the module's non-test Go files names its rule, and the rules the route
// declarations name are the ones store declares. A call names a store.OwnerRule constant that
// internal/dispatch/store/owner_rules.go declares, whose comment is the rule's reason, or a
// parameter of type store.OwnerRule of the function that makes it, whose callers bind it. It fails
// for a call that names no rule, since a read or write as the owner whose rule nobody wrote is one
// nobody judged; for a rule a declaration names that no constant holds; and for a constant no
// expression of the module names, since that rule would judge nothing. The rules a request may run
// are read from the declarations alone (apiRoute.OwnerRules), so no second list holds them.
//
// Before it reads the module, the scan reads a planted file holding one call of each kind, so a
// module that holds no call reads as one the scan could have seen.
func TestOwnerReadsAreTheListedRules(t *testing.T) {
	t.Parallel()
	planted := `package planted

import "github.com/sjawhar/envoy/internal/dispatch/store"

func named(ctx context.Context, tx pgx.Tx) error { return store.AsOwner(ctx, tx, store.OwnerPlanted, nil) }

func bound(ctx context.Context, q store.Queryer, rule store.OwnerRule) error { return store.AsOwnerIn(ctx, q, rule, nil) }

func unnamed(b *store.WriteBatch) { store.QueueAsOwner(b, "written in place", nil) }
`
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "planted.go", planted, 0)
	if err != nil {
		t.Fatalf("parse the planted file: %v", err)
	}
	seen := ownerCallsIn(file, positions, map[string]bool{"OwnerPlanted": true})
	if got := ownerCallRules(seen); !slices.Equal(got, []string{"OwnerPlanted", "parameter rule", ""}) {
		t.Fatalf("the scan of the planted file read the rules %q, want OwnerPlanted, the parameter rule and none: it cannot see what it guards", got)
	}

	sources := moduleSources(t)
	constants := map[string]store.OwnerRule{}
	var calls []ownerCall
	named := map[string]bool{}
	for _, source := range sources {
		if filepath.ToSlash(source.path) == filepath.ToSlash(filepath.Join(moduleRoot, "internal", "dispatch", "store", "owner_rules.go")) {
			for name, value := range ownerRuleConstants(source.file) {
				constants[name] = value
			}
		}
	}
	isConstant := make(map[string]bool, len(constants))
	for name := range constants {
		isConstant[name] = true
	}
	for _, source := range sources {
		calls = append(calls, ownerCallsIn(source.file, source.positions, isConstant)...)
		for name := range ownerRuleNames(source.file, isConstant) {
			named[name] = true
		}
	}

	var faults []string
	for _, call := range calls {
		if call.rule == "" {
			faults = append(faults, fmt.Sprintf("%s: %s calls store.%s naming no rule: name a store.OwnerRule constant of store/owner_rules.go, or a parameter of type store.OwnerRule its callers bind", call.at, call.function, call.helper))
		}
	}
	values := map[store.OwnerRule]bool{}
	for _, value := range constants {
		values[value] = true
	}
	declared := 0
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		for _, rule := range route.OwnerRules {
			declared++
			if !values[rule] {
				faults = append(faults, fmt.Sprintf("%s %s names the owner rule %q, which no constant of store/owner_rules.go holds", route.Method, route.Pattern, rule))
			}
		}
	}
	for name := range constants {
		if !named[name] {
			faults = append(faults, fmt.Sprintf("the owner rule store.%s is named by no expression of the module, so it judges nothing: delete it or pass it", name))
		}
	}
	t.Logf("read %d files: %d owner calls, %d rule constants, %d rules the routes declare", len(sources), len(calls), len(constants), declared)
	if len(sources) == 0 {
		t.Fatalf("the scan read no file under %s, so it saw no call", moduleRoot)
	}
	slices.Sort(faults)
	if len(faults) > 0 {
		t.Errorf("%d owner rules fail:\n  %s", len(faults), strings.Join(faults, "\n  "))
	}
}

// ownerHelperRule is each store helper that reads or writes as the owner, with the index of the
// argument that names its rule.
var ownerHelperRule = map[string]int{"AsOwner": 2, "AsOwnerIn": 2, "QueueAsOwner": 1}

// ownerCall is one call of an owner helper: where it is, the function that makes it, the helper,
// and the rule it names: a constant by its name, "parameter <name>" for a parameter of type
// store.OwnerRule of that function, or "" for neither.
type ownerCall struct {
	at, function, helper, rule string
}

// ownerCallRules is the rule each of calls names, in order.
func ownerCallRules(calls []ownerCall) []string {
	rules := make([]string, len(calls))
	for index, call := range calls {
		rules[index] = call.rule
	}
	return rules
}

// ownerCallsIn is each call of an owner helper in file, in order: store.<helper> outside package
// store, the bare name inside it. constants holds the names of store's rule constants.
func ownerCallsIn(file *ast.File, positions *token.FileSet, constants map[string]bool) []ownerCall {
	inStore := file.Name.Name == "store"
	var calls []ownerCall
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		parameters := ownerRuleParameters(function, inStore)
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			helper := storeName(call.Fun, inStore)
			index, isHelper := ownerHelperRule[helper]
			if !isHelper {
				return true
			}
			rule := ""
			if index < len(call.Args) {
				argument := call.Args[index]
				if name := storeName(argument, inStore); constants[name] {
					rule = name
				} else if ident, ok := argument.(*ast.Ident); ok && parameters[ident.Name] {
					rule = "parameter " + ident.Name
				}
			}
			calls = append(calls, ownerCall{at: positions.Position(call.Pos()).String(), function: function.Name.Name, helper: helper, rule: rule})
			return true
		})
	}
	return calls
}

// storeName is the name expression names in package store: the selector of store.<name> outside
// it, the bare name inside it, and "" for any other expression.
func storeName(expression ast.Expr, inStore bool) string {
	switch expression := expression.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := expression.X.(*ast.Ident); ok && pkg.Name == "store" && !inStore {
			return expression.Sel.Name
		}
	case *ast.Ident:
		if inStore {
			return expression.Name
		}
	}
	return ""
}

// ownerRuleParameters is the names of function's parameters of type store.OwnerRule (OwnerRule
// inside package store).
func ownerRuleParameters(function *ast.FuncDecl, inStore bool) map[string]bool {
	names := map[string]bool{}
	for _, field := range function.Type.Params.List {
		if storeName(field.Type, inStore) != "OwnerRule" {
			continue
		}
		for _, name := range field.Names {
			names[name.Name] = true
		}
	}
	return names
}

// ownerRuleNames is each rule constant file names outside its declaration: store.<name> outside
// package store, the bare name inside it.
func ownerRuleNames(file *ast.File, constants map[string]bool) map[string]bool {
	inStore := file.Name.Name == "store"
	names := map[string]bool{}
	for _, declaration := range file.Decls {
		if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.CONST {
			continue
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			if expression, ok := node.(ast.Expr); ok {
				if name := storeName(expression, inStore); constants[name] {
					names[name] = true
				}
			}
			return true
		})
	}
	return names
}

// ownerRuleConstants is each constant of type OwnerRule file declares, by name, with its value: a
// const declaration whose spec names the type, or follows one that does with a value of its own.
func ownerRuleConstants(file *ast.File) map[string]store.OwnerRule {
	constants := map[string]store.OwnerRule{}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.CONST {
			continue
		}
		typed := false
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if value.Type != nil {
				ident, isIdent := value.Type.(*ast.Ident)
				typed = isIdent && ident.Name == "OwnerRule"
			}
			if !typed {
				continue
			}
			for index, name := range value.Names {
				if index >= len(value.Values) {
					continue
				}
				literal, ok := value.Values[index].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					continue
				}
				if text, err := strconv.Unquote(literal.Value); err == nil {
					constants[name.Name] = store.OwnerRule(text)
				}
			}
		}
	}
	return constants
}
