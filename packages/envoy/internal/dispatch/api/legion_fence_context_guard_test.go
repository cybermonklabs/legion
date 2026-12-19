//go:build !race

// The guard is static, as keyed_write_guard_test.go's is: it reads the module's source, so the
// race detector adds nothing to it.

package api

import (
	"go/ast"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// fenceContexts holds each transaction of the shared pool that a daemon route's walk reaches to a
// context that comes from the request: the request's own (http.Request.Context), a context
// parameter of a route's handler, or a context derived from one (a call that takes it and returns
// a context derived from it, as context.WithoutCancel and store.WithFenceStep do). Any other
// context (context.Background or TODO, a struct field no reached function fills from a request, a
// package variable, a call that returns a context made from none) holds none of a request's values,
// the Legion fence's step (store.WithFenceStep) among them, so a transaction begun on it commits
// without checking the fence, also when a daemon's write started it. A context reaches a function
// through its parameters: a parameter is the request's where every reached call hands it one that
// is, through a function value handed down too (retryRecord's write), and a handler's is.
type fenceContexts struct {
	guard *keyedWriteGuard
	info  *types.Info
	// params is each function's parameters, in order (nil for one with no name); defs every value
	// written to each local variable, and fields every value a function writes to each struct
	// field; values the functions handed to each parameter of a function type; returns each
	// function's return statements.
	params  map[*lockFunction][]*types.Var
	param   map[*types.Var]bool
	defs    map[*types.Var][]ast.Expr
	fields  map[*types.Var][]fieldValue
	values  map[*types.Var][]*lockFunction
	returns map[*lockFunction][]*ast.ReturnStmt
	// notRequest is each context parameter of a reached function that some reached call hands a
	// context that is not the request's, with each such context by the function it was made in;
	// mark decides it. visiting is each variable origin is reading, so one written from itself
	// (ctx = context.WithValue(ctx, ...)) ends the read.
	notRequest map[*types.Var]map[string]*contextRoot
	visiting   map[*types.Var]bool
}

// fieldValue is a value a function writes to a struct field.
type fieldValue struct {
	value ast.Expr
	in    *lockFunction
}

// contextRoot is where a context that is not the request's was made: what says so, and the
// function it was made in, which fenceGuardAllowed may name.
type contextRoot struct {
	what, in string
}

func newFenceContexts(guard *keyedWriteGuard) *fenceContexts {
	c := &fenceContexts{
		guard: guard, info: guard.graph.info, params: map[*lockFunction][]*types.Var{}, param: map[*types.Var]bool{},
		defs: map[*types.Var][]ast.Expr{}, fields: map[*types.Var][]fieldValue{}, values: map[*types.Var][]*lockFunction{},
		returns: map[*lockFunction][]*ast.ReturnStmt{}, notRequest: map[*types.Var]map[string]*contextRoot{}, visiting: map[*types.Var]bool{},
	}
	for _, source := range guard.graph.sources {
		ast.Inspect(source.file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncDecl:
				if fn, ok := c.info.Defs[n.Name].(*types.Func); ok {
					c.parameters(guard.graph.declared[fn], n.Type.Params)
				}
			case *ast.FuncLit:
				c.parameters(guard.graph.literals[n], n.Type.Params)
			}
			return true
		})
	}
	for _, fn := range guard.graph.functions {
		ast.Inspect(fn.body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				c.returns[fn] = append(c.returns[fn], n)
			case *ast.AssignStmt:
				c.assign(fn, n.Lhs, n.Rhs)
			case *ast.ValueSpec:
				names := make([]ast.Expr, len(n.Names))
				for index, name := range n.Names {
					names[index] = name
				}
				c.assign(fn, names, n.Values)
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok {
					if v, ok := c.info.Uses[key].(*types.Var); ok && v.IsField() {
						c.fields[v.Origin()] = append(c.fields[v.Origin()], fieldValue{n.Value, fn})
					}
				}
			}
			return true
		})
		for _, call := range ownCalls(fn) {
			bodies, _ := guard.graph.resolve(call.Fun)
			for _, target := range bodies {
				for index, argument := range call.Args {
					if p := c.paramAt(target, index); p != nil && isFunctionType(p.Type()) {
						c.values[p] = append(c.values[p], c.handed(argument)...)
					}
				}
			}
		}
	}
	return c
}

// parameters records fn's parameters, in order.
func (c *fenceContexts) parameters(fn *lockFunction, fields *ast.FieldList) {
	if fn == nil || fields == nil {
		return
	}
	var list []*types.Var
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			list = append(list, nil)
		}
		for _, name := range field.Names {
			v, _ := c.info.Defs[name].(*types.Var)
			list = append(list, v)
			if v != nil {
				c.param[v] = true
			}
		}
	}
	c.params[fn] = list
}

// assign records what an assignment in fn writes to each local variable and struct field.
func (c *fenceContexts) assign(fn *lockFunction, lhs, rhs []ast.Expr) {
	for index, target := range lhs {
		var value ast.Expr
		switch {
		case len(rhs) == len(lhs):
			value = rhs[index]
		case len(rhs) == 1:
			value = rhs[0]
		default:
			continue
		}
		switch t := ast.Unparen(target).(type) {
		case *ast.Ident:
			object := c.info.Defs[t]
			if object == nil {
				object = c.info.Uses[t]
			}
			if v, ok := object.(*types.Var); ok {
				c.defs[v.Origin()] = append(c.defs[v.Origin()], value)
			}
		case *ast.SelectorExpr:
			if selection, ok := c.info.Selections[t]; ok && selection.Kind() == types.FieldVal {
				if v, ok := selection.Obj().(*types.Var); ok {
					c.fields[v.Origin()] = append(c.fields[v.Origin()], fieldValue{value, fn})
				}
			}
		}
	}
}

// handed is the functions argument hands a parameter of a function type: one written in place or
// named, one a variable or a struct field holds (lockGraph.stored), or one a call returns
// (lockGraph.returnedBy).
func (c *fenceContexts) handed(argument ast.Expr) []*lockFunction {
	if call, ok := ast.Unparen(argument).(*ast.CallExpr); ok {
		return c.guard.graph.returnedBy(call)
	}
	functions, _ := c.guard.graph.resolve(argument)
	return functions
}

func (c *fenceContexts) paramAt(fn *lockFunction, index int) *types.Var {
	if index < len(c.params[fn]) {
		return c.params[fn][index]
	}
	return nil
}

// targets is the bodies call runs: what the graph resolves, and, for a call of a parameter of a
// function type, each function handed to that parameter.
func (c *fenceContexts) targets(call *ast.CallExpr) []*lockFunction {
	bodies, object := c.guard.graph.resolve(call.Fun)
	if v, ok := object.(*types.Var); ok {
		bodies = append(slices.Clone(bodies), c.values[v.Origin()]...)
	}
	return bodies
}

// mark finds the context parameters of the reached functions that are not the request's: each is
// the request's until a reached call hands it a context that is not, and then a call it hands its
// own to is checked again, until no call finds another.
func (c *fenceContexts) mark() {
	for changed := true; changed; {
		changed = false
		for fn := range c.guard.reached {
			for _, call := range ownCalls(fn) {
				for index, argument := range call.Args {
					if !isContextType(c.typeOf(argument)) {
						continue
					}
					root := c.origin(argument, nil, 0)
					if root == nil {
						continue
					}
					for _, target := range c.targets(call) {
						p := c.paramAt(target, index)
						if p == nil {
							continue
						}
						made := declaredIn(root.in)
						if c.notRequest[p] == nil {
							c.notRequest[p] = map[string]*contextRoot{}
						}
						if c.notRequest[p][made] == nil {
							c.notRequest[p][made] = &contextRoot{c.place(call, fn.name+"'s call") + ", which hands it " + root.what, root.in}
							changed = true
						}
					}
				}
			}
		}
	}
}

// origin is where the context expr evaluates to was made, nil where it is the request's or comes
// from it. env, where a function's returns are read for one call, holds what that call hands its
// context parameters.
func (c *fenceContexts) origin(expr ast.Expr, env map[*types.Var]*contextRoot, depth int) *contextRoot {
	if depth > 12 {
		return c.at(expr, "a derivation too deep to follow")
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		return c.callOrigin(e, env, depth)
	case *ast.SelectorExpr:
		selection, ok := c.info.Selections[e]
		if !ok || selection.Kind() != types.FieldVal {
			return c.at(e, "the package-level "+e.Sel.Name)
		}
		field, _ := selection.Obj().(*types.Var)
		reached := 0
		for _, written := range c.fields[field.Origin()] {
			if !c.guard.reached[written.in] {
				continue
			}
			reached++
			if root := c.origin(written.value, nil, depth+1); root != nil {
				return &contextRoot{c.place(e, "the field "+field.Name()) + ", filled from " + root.what, root.in}
			}
		}
		if reached == 0 {
			return c.at(e, "the field "+field.Name()+", which no reached function fills")
		}
		return nil
	case *ast.Ident:
		return c.identOrigin(e, env, depth)
	}
	return c.at(expr, "an expression the guard cannot follow")
}

func (c *fenceContexts) callOrigin(call *ast.CallExpr, env map[*types.Var]*contextRoot, depth int) *contextRoot {
	fn := c.function(call)
	if fn != nil && fn.FullName() == "(*net/http.Request).Context" {
		return nil
	}
	var first ast.Expr
	for _, argument := range call.Args {
		if isContextType(c.typeOf(argument)) {
			first = argument
			break
		}
	}
	if fn != nil && fn.FullName() == "github.com/sjawhar/envoy/internal/dispatch/store.WithFenceStep" {
		if len(call.Args) == 2 && c.requestStep(call.Args[1], env, depth) {
			return nil
		}
		return c.at(call, "store.WithFenceStep with a step that is not the request's")
	}
	var bodies []*lockFunction
	if fn != nil && (fn.Pkg() == nil || fn.Pkg().Path() != "context") {
		bodies = c.guard.graph.funcTargets(fn)
	}
	if len(bodies) == 0 {
		if first == nil {
			name := "a call"
			if fn != nil {
				name = functionName(fn) + "()"
			}
			return c.at(call, name+", which takes no context")
		}
		return c.origin(first, env, depth+1)
	}
	for _, body := range bodies {
		inner := map[*types.Var]*contextRoot{}
		for index, argument := range call.Args {
			if p := c.paramAt(body, index); p != nil && isContextType(c.typeOf(argument)) {
				inner[p] = c.origin(argument, env, depth+1)
			}
		}
		results := c.contextResults(fn, body)
		if len(results) == 0 {
			return c.at(call, functionName(fn)+"(), whose context its returns do not show")
		}
		for _, result := range results {
			if root := c.origin(result, inner, depth+1); root != nil {
				return root
			}
		}
	}
	return nil
}

func (c *fenceContexts) identOrigin(e *ast.Ident, env map[*types.Var]*contextRoot, depth int) *contextRoot {
	if _, none := c.info.Uses[e].(*types.Nil); none {
		return nil
	}
	v, _ := c.info.Uses[e].(*types.Var)
	if v == nil {
		return c.at(e, "an expression the guard cannot follow")
	}
	v = v.Origin()
	if c.visiting[v] {
		return nil
	}
	c.visiting[v] = true
	defer delete(c.visiting, v)
	if root, handed := env[v]; handed {
		if root != nil {
			return root
		}
	} else if c.param[v] {
		if root := c.pick(c.notRequest[v]); root != nil {
			return &contextRoot{"the parameter " + v.Name() + ", which " + root.what, root.in}
		}
	} else if v.Pkg() != nil && v.Parent() == v.Pkg().Scope() {
		return c.at(e, "the package variable "+v.Name())
	} else if len(c.defs[v]) == 0 {
		return c.at(e, "the variable "+v.Name()+", which no assignment fills")
	}
	for _, value := range c.defs[v] {
		if root := c.origin(value, env, depth+1); root != nil {
			return root
		}
	}
	return nil
}

// requestStep reports whether step, the step a store.WithFenceStep call puts on a context, is a
// request's fence step: the one the fence's check makes for a daemon's write (legion.TransactionStep),
// or the one a request's context carries (store.FenceStepOf of a context that is the request's).
func (c *fenceContexts) requestStep(step ast.Expr, env map[*types.Var]*contextRoot, depth int) bool {
	call, ok := ast.Unparen(step).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := c.function(call)
	switch {
	case fn == nil:
		return false
	case fn.FullName() == "github.com/sjawhar/envoy/internal/dispatch/legion.TransactionStep":
		return true
	case fn.FullName() == "github.com/sjawhar/envoy/internal/dispatch/store.FenceStepOf" && len(call.Args) == 1:
		return c.origin(call.Args[0], env, depth+1) == nil
	}
	return false
}

// pick is the context, among roots, that a parameter is judged by: one made in a function that
// fenceGuardAllowed does not name, where there is one, so that an allowed context handed to the
// parameter hides no other; else the first in a fixed order.
func (c *fenceContexts) pick(roots map[string]*contextRoot) *contextRoot {
	var picked *contextRoot
	for _, made := range slices.Sorted(maps.Keys(roots)) {
		root := roots[made]
		if _, allowed := c.guard.allowed[made]; !allowed {
			return root
		}
		if picked == nil {
			picked = root
		}
	}
	return picked
}

// contextResults is each expression body's return statements give for a context result of fn: by
// its place among the results the signature declares, or the call a return hands on whole.
func (c *fenceContexts) contextResults(fn *types.Func, body *lockFunction) []ast.Expr {
	results := fn.Signature().Results()
	var places []int
	for index := range results.Len() {
		if isContextType(results.At(index).Type()) {
			places = append(places, index)
		}
	}
	var found []ast.Expr
	for _, ret := range c.returns[body] {
		switch {
		case len(places) == 0:
		case len(ret.Results) == results.Len():
			for _, place := range places {
				found = append(found, ret.Results[place])
			}
		case len(ret.Results) == 1:
			found = append(found, ret.Results[0])
		}
	}
	return found
}

// typeOf is the type of expr as the graph's type information gives it, which records the objects an
// identifier or a selector names but not the type of every expression: a call's is its callee's
// first result.
func (c *fenceContexts) typeOf(expr ast.Expr) types.Type {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if object := c.info.Uses[e]; object != nil {
			return object.Type()
		}
	case *ast.SelectorExpr:
		if selection, ok := c.info.Selections[e]; ok {
			return selection.Type()
		}
		if object := c.info.Uses[e.Sel]; object != nil {
			return object.Type()
		}
	case *ast.CallExpr:
		if fn := c.function(e); fn != nil && fn.Signature().Results().Len() > 0 {
			return fn.Signature().Results().At(0).Type()
		}
	}
	return c.info.TypeOf(expr)
}

// function is the declared function or method call names, a generic one's instance included, nil
// for any other callee.
func (c *fenceContexts) function(call *ast.CallExpr) *types.Func {
	_, object := c.guard.graph.resolve(call.Fun)
	fn, _ := object.(*types.Func)
	return fn
}

// at is a context made at node from no request, in the function whose body holds node.
func (c *fenceContexts) at(node ast.Node, what string) *contextRoot {
	return &contextRoot{c.place(node, what), c.enclosing(node)}
}

// place is what, said of node, with where node is.
func (c *fenceContexts) place(node ast.Node, what string) string {
	position := c.guard.graph.sources[0].positions.Position(node.Pos())
	path, err := filepath.Rel(c.guard.graph.root, position.Filename)
	if err != nil {
		path = position.Filename
	}
	return what + " at " + filepath.ToSlash(path) + ":" + strconv.Itoa(position.Line)
}

// enclosing is the name of the innermost function whose body holds node.
func (c *fenceContexts) enclosing(node ast.Node) string {
	var inner *lockFunction
	for _, fn := range c.guard.graph.functions {
		if fn.body == nil || node.Pos() < fn.body.Pos() || node.Pos() >= fn.body.End() {
			continue
		}
		if inner == nil || fn.body.Pos() > inner.body.Pos() {
			inner = fn
		}
	}
	if inner == nil {
		return ""
	}
	return inner.name
}

// offences is each transaction of the shared pool that a reached function begins on a context that
// is not the request's, but where fenceGuardAllowed names the function that begins it or the one
// the context was made in.
func (c *fenceContexts) offences() []keyedWriteOffence {
	c.mark()
	var offences []keyedWriteOffence
	for fn := range c.guard.reached {
		for _, call := range ownCalls(fn) {
			if !c.beginsOnSharedPool(call) {
				continue
			}
			root := c.origin(call.Args[0], nil, 0)
			if root == nil {
				continue
			}
			if _, allowed := c.guard.allowed[declaredIn(root.in)]; allowed {
				continue
			}
			if offence, refused := c.guard.refused(fn, call, "a transaction of the shared pool on a context that is not the request's ("+
				root.what+"), so it holds no fence step"); refused {
				offences = append(offences, offence)
			}
		}
	}
	return offences
}

// beginsOnSharedPool reports whether call begins a transaction of the shared pool, its context its
// first argument: a Begin, BeginTx or BeginFunc of the pool, or pgx's BeginFunc or BeginTxFunc
// handed the pool.
func (c *fenceContexts) beginsOnSharedPool(call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	if receiver, method := c.guard.poolMethod(call); receiver == sharedPool {
		return method == "Begin" || method == "BeginTx" || method == "BeginFunc" || method == "BeginTxFunc"
	}
	fn := c.function(call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/jackc/pgx/v5" || (fn.Name() != "BeginFunc" && fn.Name() != "BeginTxFunc") {
		return false
	}
	return len(call.Args) > 1 && strings.TrimPrefix(types.TypeString(c.typeOf(call.Args[1]), nil), "*") == sharedPool
}

// declaredIn is the declared function name is, or holds where name is a function literal's
// ("the function literal at <place> in <function>").
func declaredIn(name string) string {
	if strings.HasPrefix(name, "the function literal at ") {
		if at := strings.LastIndex(name, " in "); at >= 0 {
			return name[at+len(" in "):]
		}
	}
	return name
}

func isContextType(t types.Type) bool {
	return t != nil && types.TypeString(t, nil) == "context.Context"
}

func isFunctionType(t types.Type) bool {
	_, ok := t.Underlying().(*types.Signature)
	return ok
}
