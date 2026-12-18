//go:build !race

package api

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// statementMethods are the methods that send one statement whose SQL is their second argument.
var statementMethods = map[string]bool{"Exec": true, "Query": true, "QueryRow": true}

// interfaceStatement is the value call sends a statement on and the statement's kind, where call
// is a statement method of an interface that may hold a bare pool (mayHoldPool), and nil for any
// other call: a pool's own statements are poolMethod's, and a transaction's are inside it.
func (g *keyedWriteGuard) interfaceStatement(call *ast.CallExpr) (ast.Expr, string) {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) < 2 {
		return nil, ""
	}
	selection, ok := g.graph.info.Selections[selector]
	if !ok || selection.Kind() != types.MethodVal || !mayHoldPool(selection.Recv()) {
		return nil, ""
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !statementMethods[method.Name()] {
		return nil, ""
	}
	parameters := method.Signature().Params()
	if parameters.Len() < 2 || !types.Identical(parameters.At(1).Type(), types.Typ[types.String]) {
		return nil, ""
	}
	return selector.X, types.TypeString(selection.Recv(), nil) + "." + method.Name()
}

func mayHoldPool(t types.Type) bool {
	return types.IsInterface(t) && !runsInside(t)
}

// runsInside reports whether a value of type t, handed down as the receiver of a statement, runs
// the statement inside a transaction: t holds Commit, as pgx.Tx does and neither a pool nor a type
// that wraps one does.
func runsInside(t types.Type) bool {
	commit, _, _ := types.LookupFieldOrMethod(t, true, nil, "Commit")
	return commit != nil
}

func (g *keyedWriteGuard) staticType(expr ast.Expr) types.Type {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if variable, ok := g.graph.info.Uses[e].(*types.Var); ok {
			return variable.Type()
		}
	case *ast.SelectorExpr:
		if selection, ok := g.graph.info.Selections[e]; ok {
			if selection.Kind() == types.FieldVal {
				return selection.Type()
			}
			return nil
		}
		if variable, ok := g.graph.info.Uses[e.Sel].(*types.Var); ok {
			return variable.Type()
		}
	}
	return nil
}

// callSite is one reached call of a function: fn's call, whose arguments are the function's own,
// or, where passed, a call fn makes that is handed the function as a value and runs it somewhere
// the guard cannot follow, so the function's arguments there cannot be placed.
type callSite struct {
	fn     *lockFunction
	call   *ast.CallExpr
	passed bool
}

// A call's arguments are the parameters only of the bodies it runs as its function, so only there do
// they place what a body is handed. A function a call is handed as a value runs where the parameter
// it is handed through is called (parameterCalls); where the guard cannot follow that parameter to
// every call of it, the function's arguments cannot be placed, so callSites gives it a passed site.
func (g *keyedWriteGuard) callSites() map[*lockFunction][]callSite {
	sites := map[*lockFunction][]callSite{}
	for fn := range g.reached {
		for _, call := range ownCalls(fn) {
			callees, _ := g.graph.resolve(call.Fun)
			for _, callee := range callees {
				sites[callee] = append(sites[callee], callSite{fn: fn, call: call})
			}
			for index, argument := range call.Args {
				values, _ := g.graph.resolve(argument)
				if len(values) == 0 {
					continue
				}
				calls, followed := g.parameterCalls(callees, index, map[parameterOf]bool{})
				for _, value := range values {
					if !followed {
						sites[value] = append(sites[value], callSite{fn: fn, call: call, passed: true})
					}
					sites[value] = append(sites[value], calls...)
				}
			}
		}
	}
	return sites
}

type parameterOf struct {
	fn    *lockFunction
	index int
}

// parameterCalls is every call that runs a function handed to callees as their parameter at index:
// a call of the parameter in a callee's own body, and, where the callee hands the parameter on as
// an argument, the calls of the parameter it is handed through there. It follows the parameter only
// where every use of it is one of those two, in the callee's own body: a callee with no body the
// graph reads, a variadic parameter, or a use of any other kind (stored, returned, read in a
// function literal) answers false.
func (g *keyedWriteGuard) parameterCalls(callees []*lockFunction, index int, seen map[parameterOf]bool) ([]callSite, bool) {
	if len(callees) == 0 {
		return nil, false
	}
	var calls []callSite
	for _, callee := range callees {
		object := g.objects[callee]
		if object == nil || callee.body == nil {
			return nil, false
		}
		params := object.Signature().Params()
		if index >= params.Len() || object.Signature().Variadic() && index == params.Len()-1 {
			return nil, false
		}
		if seen[parameterOf{callee, index}] {
			continue
		}
		seen[parameterOf{callee, index}] = true
		parameter := params.At(index)
		names := func(expr ast.Expr) bool {
			ident, ok := ast.Unparen(expr).(*ast.Ident)
			return ok && g.graph.info.Uses[ident] == parameter
		}
		uses, followed := 0, 0
		ast.Inspect(callee.body, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && g.graph.info.Uses[ident] == parameter {
				uses++
			}
			return true
		})
		ok := true
		ast.Inspect(callee.body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				if names(n.Fun) {
					calls = append(calls, callSite{fn: callee, call: n})
					followed++
				}
				for at, argument := range n.Args {
					if !names(argument) {
						continue
					}
					handed, _ := g.graph.resolve(n.Fun)
					more, through := g.parameterCalls(handed, at, seen)
					ok = ok && through
					calls = append(calls, more...)
					followed++
				}
			}
			return true
		})
		if !ok || followed != uses {
			return nil, false
		}
	}
	return calls, true
}

type judgment struct {
	fn   *lockFunction
	at   ast.Node
	sql  ast.Expr
	what string
}

// throughInterface is each bare statement the statement call sends in fn on receiver - a value of
// an interface that may hold a bare pool (interfaceStatement), what its kind and sql its SQL - is on
// a keyed path.
// A receiver that is one of fn's own parameters, and one fn never assigns (reassigned), is followed
// up each reached call of fn (callSites). There a value whose type runs the statement inside a
// transaction (runsInside) leaves that path nothing to judge; an interface value the caller holds as
// such a parameter of its own is followed further; and any other value - a pool, a type that may
// wrap one, a field, a local, a call's result, the parameter of a function no reached call names -
// may be the pool, so the statement is bare there. SQL that is one of fn's own parameters, and one
// fn never assigns, is read, as a carrier's is (keyedWriteGuard.carriers), from the argument the
// caller on that path names, and from that caller's callers where it is such a parameter in turn;
// SQL in a parameter its function assigns is judged where it is sent, so it reads as unreadable.
func (g *keyedWriteGuard) throughInterface(sites map[*lockFunction][]callSite, fn *lockFunction, call *ast.CallExpr, receiver, sql ast.Expr, what string) []judgment {
	// sent is the statement as one path names it so far, and carried the parameter of its
	// function that holds its SQL, -1 where the SQL is read where it is written.
	type sent struct {
		judgment
		carried int
	}
	type path struct {
		fn       *lockFunction
		receiver int
		sent
	}
	named := func(site callSite, statement sent) sent {
		sql := site.call.Args[statement.carried]
		moved := sent{judgment{site.fn, site.call, sql, "statement for " + statement.fn.name}, -1}
		if index, carried := g.parameter(site.fn, sql); carried && !g.reassigned(site.fn, index) {
			moved.carried = index
		}
		return moved
	}
	var judged []judgment
	followed := map[sent]bool{}
	var bare func(statement sent)
	bare = func(statement sent) {
		callers := sites[statement.fn]
		if statement.carried < 0 || len(callers) == 0 {
			judged = append(judged, statement.judgment)
			return
		}
		if followed[statement] {
			return
		}
		followed[statement] = true
		for _, site := range callers {
			switch {
			case site.passed:
				judged = append(judged, statement.judgment)
			case statement.carried < len(site.call.Args):
				bare(named(site, statement))
			}
		}
	}
	if planted, ok := g.planted[call]; ok {
		sql = planted
	}
	start := sent{judgment{fn, call, sql, what}, -1}
	if index, carried := g.parameter(fn, sql); carried && !g.reassigned(fn, index) {
		start.carried = index
	}
	index, held := g.parameter(fn, receiver)
	if !held || g.reassigned(fn, index) {
		bare(start)
		return judged
	}
	queue := []path{{fn, index, start}}
	seen := map[path]bool{}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		callers := sites[next.fn]
		if len(callers) == 0 {
			bare(next.sent)
			continue
		}
		for _, site := range callers {
			if site.passed {
				judged = append(judged, next.sent.judgment)
				continue
			}
			if next.receiver >= len(site.call.Args) {
				continue
			}
			statement := next.sent
			if statement.carried >= 0 && statement.carried < len(site.call.Args) {
				statement = named(site, statement)
			}
			value := site.call.Args[next.receiver]
			typ := g.staticType(value)
			switch {
			case typ != nil && runsInside(typ):
				continue
			case typ != nil && mayHoldPool(typ):
				if index, held := g.parameter(site.fn, value); held && !g.reassigned(site.fn, index) {
					queue = append(queue, path{site.fn, index, statement})
					continue
				}
			}
			bare(statement)
		}
	}
	return judged
}

// reassigned reports whether fn's body assigns its parameter at index, or takes its address: a
// statement sent on it there may not go on the value fn's caller passed.
func (g *keyedWriteGuard) reassigned(fn *lockFunction, index int) bool {
	if g.assigned[fn][index] {
		return true
	}
	object := g.objects[fn]
	if object == nil || fn.body == nil {
		return true
	}
	parameter := object.Signature().Params().At(index)
	names := func(expr ast.Expr) bool {
		ident, ok := ast.Unparen(expr).(*ast.Ident)
		return ok && g.graph.info.Uses[ident] == parameter
	}
	found := false
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			found = found || slices.ContainsFunc(n.Lhs, names)
		case *ast.RangeStmt:
			found = found || n.Tok == token.ASSIGN && (n.Key != nil && names(n.Key) || n.Value != nil && names(n.Value))
		case *ast.UnaryExpr:
			found = found || n.Op == token.AND && names(n.X)
		}
		return !found
	})
	return found
}
