// Command identifier-event-census writes cmd/dispatch/testdata/identifier-refusals/route-events.json,
// the event types each Dispatch API route's handler can give an event it writes, from which WB-1's
// recipient predictor reads a route's class (identifier_refusals_wtob_predict_refusal_e2e_test.go).
// Run it at the root of packages/envoy in a checkout of the tested main, with this command and
// cmd/internal/routegraph copied in where that checkout lacks them:
//
//	go run ./cmd/identifier-event-census -out cmd/dispatch/testdata/identifier-refusals/route-events.json
//
// It loads the module's internal packages from source, walks from each route's handler as the read
// census does (routegraph.Successors: static calls, calls on the module's interfaces, functions named
// as values and closures, never entering another route's handler), and records each string constant
// a reached function holds that contracts.DispatchEventTypes lists, a literal or a named constant,
// with each place it stands. A type is a candidate: the handler can reach code that names it, which
// a route's class narrows to the events one request appends.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/cmd/internal/routegraph"
)

// census is the file's content: B's commit, and by route ("POST /api/v1/issues") each event type its
// handler reaches with the places that name it.
type census struct {
	BaseCommit string                      `json:"base_commit"`
	Routes     map[string][]routeEventType `json:"routes"`
}

type routeEventType struct {
	Type string   `json:"type"`
	At   []string `json:"at"`
}

func main() {
	out := flag.String("out", "", "the census file to write")
	flag.Parse()
	if *out == "" {
		fail(errors.New("-out is required"))
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	fail(err)
	moduleDir, err := filepath.Abs(".")
	fail(err)
	loaded, err := routegraph.Load(routegraph.LoadConfig{Dir: moduleDir, Errors: os.Stderr}, "./internal/...")
	fail(err)
	prog, infos, apiPkg := loaded.SSA, loaded.Infos, loaded.API
	if apiPkg == nil {
		fail(errors.New("package internal/dispatch/api not loaded"))
	}
	eventTypes := dispatchEventTypes(loaded)
	if len(eventTypes) == 0 {
		fail(errors.New("contracts.DispatchEventTypes holds no type"))
	}
	moduleTypes := routegraph.ModuleTypes(prog)
	routes := routegraph.Routes(prog, apiPkg)
	handlers := map[*ssa.Function]bool{}
	for _, r := range routes {
		for _, f := range r.Roots {
			handlers[f] = true
		}
	}
	rel := func(pos token.Pos) string {
		p := prog.Fset.Position(pos)
		name, err := filepath.Rel(moduleDir, p.Filename)
		if err != nil {
			name = p.Filename
		}
		return name + ":" + strconv.Itoa(p.Line)
	}
	c := census{BaseCommit: strings.TrimSpace(string(head)), Routes: map[string][]routeEventType{}}
	for _, r := range routes {
		found := map[string]map[string]bool{}
		for _, fn := range reached(prog, r.Roots, handlers, moduleTypes) {
			for typ, at := range namedEventTypes(fn, infos, eventTypes, rel) {
				if found[typ] == nil {
					found[typ] = map[string]bool{}
				}
				for _, place := range at {
					found[typ][place] = true
				}
			}
		}
		var types []routeEventType
		for _, typ := range slices.Sorted(maps.Keys(found)) {
			types = append(types, routeEventType{Type: typ, At: slices.Sorted(maps.Keys(found[typ]))})
		}
		for _, p := range r.FullPatterns() {
			c.Routes[r.Method+" "+p] = types
		}
	}
	raw, err := json.MarshalIndent(c, "", " ")
	fail(err)
	fail(os.WriteFile(*out, append(raw, '\n'), 0o644))
	fmt.Fprintf(os.Stderr, "routes %d, event types %d, base %s\n", len(c.Routes), len(eventTypes), c.BaseCommit)
}

// reached is each function a walk from roots enters, roots first.
func reached(prog *ssa.Program, roots []*ssa.Function, handlers map[*ssa.Function]bool, moduleTypes []types.Type) []*ssa.Function {
	seen := map[*ssa.Function]bool{}
	var order []*ssa.Function
	for _, r := range roots {
		if !seen[r] {
			seen[r] = true
			order = append(order, r)
		}
	}
	for i := 0; i < len(order); i++ {
		for _, next := range routegraph.Successors(prog, order[i], moduleTypes) {
			if seen[next] || handlers[next] && !slices.Contains(roots, next) || !routegraph.Walkable(next) {
				continue
			}
			seen[next] = true
			order = append(order, next)
		}
	}
	return order
}

// namedEventTypes is each event type fn's own syntax names, a string literal or a constant, with
// the places it stands; a closure's syntax is its own function's, so the walk reads it once.
func namedEventTypes(fn *ssa.Function, infos map[*types.Package]*types.Info, eventTypes map[string]bool, rel func(token.Pos) string) map[string][]string {
	syntax := fn.Syntax()
	if syntax == nil || fn.Pkg == nil {
		return nil
	}
	info := infos[fn.Pkg.Pkg]
	if info == nil {
		return nil
	}
	var body ast.Node
	switch s := syntax.(type) {
	case *ast.FuncDecl:
		body = s.Body
	case *ast.FuncLit:
		body = s.Body
	}
	if body == nil {
		return nil
	}
	found := map[string][]string{}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, closure := n.(*ast.FuncLit); closure {
			return false
		}
		expr, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		tv, ok := info.Types[expr]
		if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			return true
		}
		if typ := constant.StringVal(tv.Value); eventTypes[typ] {
			found[typ] = append(found[typ], rel(expr.Pos()))
			return false
		}
		return true
	})
	return found
}

// dispatchEventTypes is the strings of contracts.DispatchEventTypes, read from its declaration.
func dispatchEventTypes(loaded *routegraph.Program) map[string]bool {
	types := map[string]bool{}
	for _, pkg := range loaded.Packages {
		if pkg.PkgPath != routegraph.ModulePath+"/internal/contracts" {
			continue
		}
		for _, file := range pkg.Syntax {
			ast.Inspect(file, func(n ast.Node) bool {
				vs, ok := n.(*ast.ValueSpec)
				if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "DispatchEventTypes" || len(vs.Values) != 1 {
					return true
				}
				if lit, ok := vs.Values[0].(*ast.CompositeLit); ok {
					for _, elt := range lit.Elts {
						if tv, ok := pkg.TypesInfo.Types[elt]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
							types[constant.StringVal(tv.Value)] = true
						}
					}
				}
				return false
			})
		}
	}
	return types
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "identifier-event-census:", err)
		os.Exit(1)
	}
}
