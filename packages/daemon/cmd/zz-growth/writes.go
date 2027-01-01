package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strings"
)

// This file records what can change a value after the code that makes it: writes that reach a list
// or map literal through any name that holds it, values that leave the places the flow follows,
// the zero values the source creates, and the types of the source that reach code the check cannot
// see. The flow reads a literal's elements, a variable's assignments and a field's assignments; each
// rule here keeps one of those reads complete.

// listWrite is an expression whose list or map literal a write can change. Deep marks a write that
// can also reach every literal the value holds, as code the check cannot see can. Fresh marks an
// expression whose list is one the source made new, which can hold no literal it does not name;
// settleEffects sets it once the walk has seen every assignment. Elem marks a write that changes
// only which values the list's elements hold, and not where its literal ends: a store of value at
// key, a copy of the elements of from, a sort, or a delete that can leave a zero value of zero.
type listWrite struct {
	info  *types.Info
	base  ast.Expr
	pos   token.Pos
	deep  bool
	fresh bool
	elem  bool
	key   ast.Expr
	value ast.Expr
	from  ast.Expr
	zero  types.Type
}

// typedAt is a type whose zero value the source creates, at the place it does.
type typedAt struct {
	t   types.Type
	pos token.Pos
}

// pendingReach is a type parameter whose values reach code the check cannot see, resolved to its
// type arguments once the walk has seen every instantiation.
type pendingReach struct {
	param     *types.TypeParam
	reference bool
	pos       token.Pos
	marks     map[*types.TypeName]token.Pos
}

// listEffect is what a call of code the check cannot see can do to a list or map an argument holds.
type listEffect uint8

const (
	effectReads   listEffect = iota // reads it, and keeps no reference to it
	effectKeeps                     // keeps a reference that a later call can give back
	effectChanges                   // can change it, or anything it holds
)

// outsideEffect classifies a function of a package outside the source. A function of
// readOnlyPackages reads its arguments, except that sort, slices and maps reorder, delete, insert
// and grow in place, and context keeps the values it is given.
func outsideEffect(path, name string) listEffect {
	switch path {
	case "slices":
		switch name {
		case "Contains", "ContainsFunc", "Index", "IndexFunc", "Equal", "EqualFunc", "Compare", "CompareFunc", "Max", "MaxFunc",
			"Min", "MinFunc", "BinarySearch", "BinarySearchFunc", "IsSorted", "IsSortedFunc", "Clone", "Concat", "Repeat",
			"Collect", "Sorted", "SortedFunc", "SortedStableFunc":
			return effectReads
		case "All", "Values", "Backward", "Chunk":
			return effectKeeps
		}
		return effectChanges
	case "sort":
		if strings.HasPrefix(name, "Search") || strings.HasPrefix(name, "IsSorted") || strings.HasSuffix(name, "AreSorted") || name == "Find" {
			return effectReads
		}
		return effectChanges
	case "maps":
		switch name {
		case "Equal", "EqualFunc", "Clone":
			return effectReads
		case "All", "Keys", "Values":
			return effectKeeps
		}
		return effectChanges
	case "context":
		return effectKeeps
	case "encoding/json":
		switch name {
		case "Marshal", "MarshalIndent", "Valid":
			return effectReads // each reads its argument and gives new bytes
		}
	case "os/exec":
		if name == "Command" || name == "CommandContext" {
			return effectReads // each copies its arguments into the new command
		}
	}
	if readOnlyCall(path, name) {
		return effectReads
	}
	return effectChanges
}

// freshResults are functions outside the source whose result is a list they make new.
var freshResults = map[string]bool{
	"strings.Split": true, "strings.SplitN": true, "strings.SplitAfter": true, "strings.SplitAfterN": true,
	"strings.Fields": true, "strings.FieldsFunc": true, "bytes.Split": true, "bytes.SplitN": true, "bytes.Fields": true,
	"slices.Clone": true, "slices.Concat": true, "slices.Repeat": true, "slices.Collect": true, "slices.Sorted": true,
	"slices.SortedFunc": true, "slices.SortedStableFunc": true, "maps.Clone": true, "maps.Collect": true,
}

// execReads are the methods of os/exec's Cmd that read the command and change none of its fields.
var execReads = map[string]bool{
	"Run": true, "Start": true, "Wait": true, "Output": true, "CombinedOutput": true, "String": true, "Environ": true,
	"StdinPipe": true, "StdoutPipe": true, "StderrPipe": true,
}

func isInterfaceType(t types.Type) bool {
	if _, param := types.Unalias(t).(*types.TypeParam); param {
		return false
	}
	return types.IsInterface(t)
}

// effects records what one node can change after the code that makes a value.
func (flow *goFlow) effects(info *types.Info, node ast.Node, stack []ast.Node) {
	switch n := node.(type) {
	case *ast.Ident:
		flow.instance(info, n)
	case *ast.FuncDecl:
		flow.receiverParams(info, n)
		flow.namedResults(info, n.Type)
	case *ast.FuncLit:
		flow.namedResults(info, n.Type)
	case *ast.AssignStmt:
		flow.assignEffects(info, n)
	case *ast.IncDecStmt:
		flow.storeEffect(info, n.X, nil, n.Pos(), false)
	case *ast.RangeStmt:
		if n.Tok == token.ASSIGN {
			flow.storeEffect(info, n.Key, nil, n.Pos(), false)
			flow.storeEffect(info, n.Value, nil, n.Pos(), false)
		}
	case *ast.ValueSpec:
		flow.specEffects(info, n)
	case *ast.ReturnStmt:
		flow.returnEffects(info, n, stack)
	case *ast.SendStmt:
		flow.escaping = append(flow.escaping, n.Value)
		if typed, ok := info.Types[n.Chan]; ok && typed.Type != nil {
			if ch, ok := typed.Type.Underlying().(*types.Chan); ok {
				flow.convert(info, ch.Elem(), n.Value, n.Value.Pos())
			}
		}
	case *ast.CompositeLit:
		flow.literalEffects(info, n)
	case *ast.IndexExpr:
		if typed, ok := info.Types[n.X]; ok && typed.Type != nil {
			if m, ok := typed.Type.Underlying().(*types.Map); ok {
				flow.zeroType(m.Elem(), n.Pos()) // a key the map does not hold gives the zero value
			}
		}
	case *ast.TypeAssertExpr:
		if n.Type != nil {
			// A failed assertion with a second result gives the zero value, and a value made by
			// reflection outside the source can be a zero value of any type the source names.
			if typed, ok := info.Types[n.Type]; ok && typed.Type != nil {
				flow.zeroType(typed.Type, n.Pos())
			}
		}
	case *ast.CaseClause:
		if len(stack) >= 3 {
			if _, typeSwitch := stack[len(stack)-3].(*ast.TypeSwitchStmt); typeSwitch {
				for _, expr := range n.List {
					if typed, ok := info.Types[expr]; ok && typed.IsType() {
						flow.zeroType(typed.Type, expr.Pos())
					}
				}
			}
		}
	case *ast.UnaryExpr:
		if n.Op == token.ARROW {
			if typed, ok := info.Types[n.X]; ok && typed.Type != nil {
				if ch, ok := typed.Type.Underlying().(*types.Chan); ok {
					flow.zeroType(ch.Elem(), n.Pos()) // a closed channel gives the zero value
				}
			}
		}
	case *ast.SliceExpr:
		flow.sliceEffects(info, n, stack)
	case *ast.SelectorExpr:
		flow.selectorEffects(info, n)
	case *ast.CallExpr:
		flow.callEffects(info, n, stack)
	}
}

// instance records the type arguments of an instantiation of a generic function or type.
func (flow *goFlow) instance(info *types.Info, ident *ast.Ident) {
	inst, ok := info.Instances[ident]
	if !ok || inst.TypeArgs == nil {
		return
	}
	var params *types.TypeParamList
	switch obj := info.Uses[ident].(type) {
	case *types.Func:
		if signature, ok := obj.Origin().Type().(*types.Signature); ok {
			params = signature.TypeParams()
		}
	case *types.TypeName:
		if named, ok := types.Unalias(obj.Type()).(*types.Named); ok {
			params = named.Origin().TypeParams()
		}
	}
	for i := 0; params != nil && i < params.Len() && i < inst.TypeArgs.Len(); i++ {
		flow.typeArgs[params.At(i)] = append(flow.typeArgs[params.At(i)], inst.TypeArgs.At(i))
	}
}

// receiverParams ties the type parameters a method's receiver declares to those of its type, whose
// instantiations give both their arguments.
func (flow *goFlow) receiverParams(info *types.Info, decl *ast.FuncDecl) {
	fn, ok := info.Defs[decl.Name].(*types.Func)
	if !ok {
		return
	}
	signature, ok := fn.Type().(*types.Signature)
	if !ok || signature.Recv() == nil || signature.RecvTypeParams().Len() == 0 {
		return
	}
	recv := signature.Recv().Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	named, ok := types.Unalias(recv).(*types.Named)
	if !ok {
		return
	}
	declared := named.Origin().TypeParams()
	for i := 0; i < signature.RecvTypeParams().Len() && i < declared.Len(); i++ {
		flow.paramAlias[signature.RecvTypeParams().At(i)] = declared.At(i)
	}
}

// typeArguments gives the types a type parameter can be: each argument an instantiation gives it,
// resolved again where that argument is itself a type parameter.
func (flow *goFlow) typeArguments(param *types.TypeParam) []types.Type {
	var found []types.Type
	seen := map[*types.TypeParam]bool{}
	queue := []*types.TypeParam{param}
	for len(queue) > 0 {
		p := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		if alias, ok := flow.paramAlias[p]; ok {
			queue = append(queue, alias)
		}
		for _, arg := range flow.typeArgs[p] {
			if inner, ok := types.Unalias(arg).(*types.TypeParam); ok {
				queue = append(queue, inner)
				continue
			}
			found = append(found, arg)
		}
	}
	return found
}

// namedResults gives each named result its zero value, which a bare return gives where no
// assignment ran.
func (flow *goFlow) namedResults(info *types.Info, ft *ast.FuncType) {
	if ft == nil || ft.Results == nil {
		return
	}
	for _, field := range ft.Results.List {
		for _, name := range field.Names {
			if v, ok := info.Defs[name].(*types.Var); ok {
				flow.assigns[v.Origin()] = append(flow.assigns[v.Origin()], flowAssignment{how: assignZero, pos: name.Pos(), typ: v.Type()})
				flow.zeroType(v.Type(), name.Pos())
			}
		}
	}
}

// specEffects records a declaration's zero values, and its conversions to an interface type.
func (flow *goFlow) specEffects(info *types.Info, n *ast.ValueSpec) {
	for i, name := range n.Names {
		v, ok := info.Defs[name].(*types.Var)
		if !ok {
			continue
		}
		switch {
		case len(n.Values) == 0:
			flow.zeroType(v.Type(), name.Pos())
		case len(n.Values) == len(n.Names):
			flow.convert(info, v.Type(), n.Values[i], n.Values[i].Pos())
		}
	}
}

// assignEffects records the writes, escapes and conversions of an assignment.
func (flow *goFlow) assignEffects(info *types.Info, n *ast.AssignStmt) {
	for i, lhs := range n.Lhs {
		var rhs ast.Expr
		if len(n.Lhs) == len(n.Rhs) {
			rhs = n.Rhs[i]
		}
		flow.storeEffect(info, lhs, rhs, n.Pos(), n.Tok == token.ASSIGN && rhs != nil)
		if n.Tok != token.ASSIGN {
			continue
		}
		flow.fieldStore(info, lhs, rhs, n, i)
		target, ok := info.Types[lhs]
		if !ok || target.Type == nil {
			continue
		}
		if rhs != nil {
			flow.convert(info, target.Type, rhs, rhs.Pos())
			continue
		}
		if len(n.Rhs) == 1 {
			if tuple, ok := info.Types[n.Rhs[0]].Type.(*types.Tuple); ok && i < tuple.Len() && isInterfaceType(target.Type) {
				flow.reach(tuple.At(i).Type(), n.Rhs[0].Pos())
			}
		}
	}
}

// fieldStore records a store to a field of a value that can hold a function: a struct the check
// does not follow can reach code it cannot see, which can then call the function, so valueCalls
// takes the function's value as escaped. A store of one result of a call records the call.
func (flow *goFlow) fieldStore(info *types.Info, lhs, rhs ast.Expr, n *ast.AssignStmt, i int) {
	selector, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
	if !ok {
		return
	}
	if selection := info.Selections[selector]; selection == nil || selection.Kind() != types.FieldVal {
		return
	}
	if typed, ok := info.Types[lhs]; ok && typed.Type != nil && !holdsFunc(typed.Type, map[types.Type]bool{}) {
		return
	}
	if rhs != nil {
		flow.fieldFuncs = append(flow.fieldFuncs, rhs)
		return
	}
	if len(n.Rhs) == 1 {
		if call, ok := ast.Unparen(n.Rhs[0]).(*ast.CallExpr); ok {
			flow.fieldCalls = append(flow.fieldCalls, fieldCall{call: call, index: i})
			return
		}
		flow.fieldFuncs = append(flow.fieldFuncs, n.Rhs[0])
	}
}

// fieldCall is one result of a call that a store gives a field, in fieldStore.
type fieldCall struct {
	call  *ast.CallExpr
	index int
}

// storeEffect records a store to lhs: one to an element writes the list or map that holds it, and
// one through a pointer writes what the pointer points to. Either sends its value where the flow
// does not follow it. Elem marks a store that gives an element rhs alone.
func (flow *goFlow) storeEffect(info *types.Info, lhs, rhs ast.Expr, pos token.Pos, elem bool) {
	if lhs == nil {
		return
	}
	write := listWrite{info: info, pos: pos}
	switch l := ast.Unparen(lhs).(type) {
	case *ast.IndexExpr:
		write.base = l.X
		if elem {
			write.elem, write.key, write.value = true, l.Index, rhs
		}
	case *ast.IndexListExpr:
		write.base = l.X
	case *ast.StarExpr:
		write.base = l.X
	default:
		return
	}
	flow.writes = append(flow.writes, write)
	if rhs != nil {
		flow.escaping = append(flow.escaping, rhs)
	}
}

// returnEffects records a return's conversions to an interface result.
func (flow *goFlow) returnEffects(info *types.Info, n *ast.ReturnStmt, stack []ast.Node) {
	signature := flow.signature[enclosingFunc(stack)]
	if signature == nil {
		return
	}
	results := signature.Results()
	if len(n.Results) == results.Len() {
		for i, result := range n.Results {
			flow.convert(info, results.At(i).Type(), result, result.Pos())
		}
		return
	}
	if len(n.Results) == 1 {
		if tuple, ok := info.Types[n.Results[0]].Type.(*types.Tuple); ok {
			for i := 0; i < tuple.Len() && i < results.Len(); i++ {
				if isInterfaceType(results.At(i).Type()) {
					flow.reach(tuple.At(i).Type(), n.Results[0].Pos())
				}
			}
		}
	}
}

// literalEffects records the zero values a composite literal leaves, and its conversions of
// elements to an interface type.
func (flow *goFlow) literalEffects(info *types.Info, lit *ast.CompositeLit) {
	typed, ok := info.Types[lit]
	if !ok || typed.Type == nil {
		return
	}
	t := typed.Type.Underlying()
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem().Underlying()
	}
	keyed := false
	for _, element := range lit.Elts {
		if _, ok := element.(*ast.KeyValueExpr); ok {
			keyed = true
		}
	}
	switch u := t.(type) {
	case *types.Struct:
		given := map[*types.Var]bool{}
		for i, element := range lit.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := pair.Key.(*ast.Ident); ok {
					if field, ok := info.Uses[key].(*types.Var); ok {
						given[field.Origin()] = true
						flow.convert(info, field.Type(), pair.Value, pair.Value.Pos())
					}
				}
				continue
			}
			if i < u.NumFields() {
				given[u.Field(i).Origin()] = true
				flow.convert(info, u.Field(i).Type(), element, element.Pos())
			}
		}
		for field := range u.Fields() {
			if !given[field.Origin()] {
				flow.zeroField(field, lit.Pos())
			}
		}
	case *types.Slice:
		if keyed {
			flow.zeroType(u.Elem(), lit.Pos())
		}
		for _, element := range lit.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			flow.convert(info, u.Elem(), element, element.Pos())
		}
	case *types.Array:
		if keyed || int64(len(lit.Elts)) < u.Len() {
			flow.zeroType(u.Elem(), lit.Pos())
		}
		for _, element := range lit.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			flow.convert(info, u.Elem(), element, element.Pos())
		}
	case *types.Map:
		for _, element := range lit.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				flow.convert(info, u.Key(), pair.Key, pair.Key.Pos())
				flow.convert(info, u.Elem(), pair.Value, pair.Value.Pos())
			}
		}
	}
}

// sliceEffects records a slice expression with an upper bound: append on the part can write past
// its end into the list it cuts, and a bound past the length shows elements no store set.
func (flow *goFlow) sliceEffects(info *types.Info, e *ast.SliceExpr, stack []ast.Node) {
	if e.High == nil {
		return
	}
	typed, ok := info.Types[e.X]
	if !ok || typed.Type == nil || isString(typed.Type) {
		return
	}
	var elem types.Type
	switch u := typed.Type.Underlying().(type) {
	case *types.Slice:
		elem = u.Elem()
	case *types.Array:
		elem = u.Elem()
	case *types.Pointer:
		if array, ok := u.Elem().Underlying().(*types.Array); ok {
			elem = array.Elem()
		}
	}
	if elem != nil {
		flow.zeroType(elem, e.Pos())
	}
	if e.Max != nil && types.ExprString(e.Max) == types.ExprString(e.High) {
		return // the part has no room past its end
	}
	if len(stack) >= 2 {
		switch parent := stack[len(stack)-2].(type) {
		case *ast.RangeStmt:
			if parent.X == ast.Expr(e) {
				return
			}
		case *ast.CallExpr:
			if flow.readsArgument(info, parent, e) {
				return
			}
		}
	}
	flow.writes = append(flow.writes, listWrite{info: info, base: e.X, pos: e.Pos()})
}

// readsArgument says whether a call only reads the list arg is: a function outside the source that
// reads its arguments, the list append or copy copies from, or len or cap.
func (flow *goFlow) readsArgument(info *types.Info, call *ast.CallExpr, arg ast.Expr) bool {
	fun := flow.callee(info, call.Fun)
	if typed := info.Types[fun]; typed.IsBuiltin() {
		ident, _ := fun.(*ast.Ident)
		switch {
		case ident == nil:
			return false
		case ident.Name == "len" || ident.Name == "cap":
			return true
		case ident.Name == "append":
			return len(call.Args) >= 2 && call.Args[len(call.Args)-1] == arg && call.Ellipsis.IsValid()
		case ident.Name == "copy":
			return len(call.Args) == 2 && call.Args[1] == arg
		}
		return false
	}
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if pkg := packageName(info, selector.X); pkg != nil && info.Uses[selector.Sel] == nil {
			return outsideEffect(pkg.Imported().Path(), selector.Sel.Name) == effectReads
		}
	}
	return false
}

// selectorEffects records a method of a pointer receiver selected on a value, which takes the
// value's address, and a method value, whose receiver goes where the flow does not follow it.
func (flow *goFlow) selectorEffects(info *types.Info, e *ast.SelectorExpr) {
	selection := info.Selections[e]
	if selection == nil || selection.Kind() != types.MethodVal {
		return
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok {
		return
	}
	signature, ok := fn.Type().(*types.Signature)
	if !ok || signature.Recv() == nil {
		return
	}
	_, pointerRecv := signature.Recv().Type().(*types.Pointer)
	if typed, ok := info.Types[e.X]; ok && typed.Type != nil && pointerRecv && !isInterfaceType(typed.Type) {
		if _, pointer := typed.Type.Underlying().(*types.Pointer); !pointer {
			flow.addressOf(info, e.X, e.Pos())
		}
	}
	if !flow.called[e.Sel] {
		flow.escaping = append(flow.escaping, e.X)
	}
}

// callEffects records what a call can change: the lists a builtin writes or the zero values it
// creates, a conversion, the arguments of a call of a function value, which go where the flow does
// not follow them, and the arguments of code outside the source.
func (flow *goFlow) callEffects(info *types.Info, call *ast.CallExpr, stack []ast.Node) {
	fun := flow.callee(info, call.Fun)
	typed := info.Types[fun]
	switch {
	case typed.IsType():
		if len(call.Args) == 1 {
			flow.convert(info, typed.Type, call.Args[0], call.Pos())
			flow.structConversion(info, typed.Type, call.Args[0], call.Pos())
		}
		return
	case typed.IsBuiltin():
		flow.builtinEffects(info, fun, call)
		return
	}
	if signature, ok := typed.Type.(*types.Signature); ok {
		params := signature.Params()
		for i, arg := range call.Args {
			var param types.Type
			switch {
			case signature.Variadic() && i >= params.Len()-1 && params.Len() > 0:
				param = params.At(params.Len() - 1).Type()
				if slice, ok := param.(*types.Slice); ok && !call.Ellipsis.IsValid() {
					param = slice.Elem()
				}
			case i < params.Len():
				param = params.At(i).Type()
			}
			if param != nil {
				flow.convert(info, param, arg, arg.Pos())
			}
		}
	}
	switch f := fun.(type) {
	case *ast.FuncLit:
		return
	case *ast.Ident:
		switch info.Uses[f].(type) {
		case *types.Func:
			return
		case *types.Var:
			flow.escaping = append(flow.escaping, call.Args...)
			return
		}
		flow.outsideCall(info, call, nil, effectChanges)
		return
	case *ast.SelectorExpr:
		if selection := info.Selections[f]; selection != nil {
			switch selection.Kind() {
			case types.MethodVal:
				if fn, ok := selection.Obj().(*types.Func); ok && isInterfaceMethod(fn) {
					// An interface method can run code outside the source that implements it; a
					// receiver of a type of the source runs the source's own method.
					flow.outsideCall(info, call, nil, effectChanges)
				}
				return
			default:
				flow.escaping = append(flow.escaping, call.Args...)
				return
			}
		}
		if pkg := packageName(info, f.X); pkg != nil {
			if _, ok := info.Uses[f.Sel].(*types.Func); ok {
				return
			}
			path := pkg.Imported().Path()
			effect := outsideEffect(path, f.Sel.Name)
			if effect == effectChanges && readOnlyCall(path, f.Sel.Name) {
				// sort, slices and maps change only the elements they are given, and can leave
				// zero values in a list's freed room.
				for _, arg := range call.Args {
					if t, ok := info.Types[arg]; ok && t.Type != nil {
						switch u := t.Type.Underlying().(type) {
						case *types.Slice:
							flow.zeroType(u.Elem(), arg.Pos())
						case *types.Map:
							flow.zeroType(u.Elem(), arg.Pos())
						}
					}
				}
			}
			if flow.elementWrite(info, call, path, f.Sel.Name) {
				flow.outsideArgs = append(flow.outsideArgs, call.Args...)
				return
			}
			flow.outsideCall(info, call, nil, effect)
			return
		}
		flow.outsideCall(info, call, f.X, flow.outsideMethod(info, f))
		return
	}
	flow.escaping = append(flow.escaping, call.Args...)
}

// outsideMethod classifies a method of a value whose type the check cannot resolve: pgx's and
// database/sql's methods that send SQL read their arguments, as do pgx.Identifier's Sanitize on a
// literal and os/exec's methods that run a command, on an exec.Cmd literal or on what os/exec's
// Command or CommandContext gives; any other can change what it is given.
func (flow *goFlow) outsideMethod(info *types.Info, f *ast.SelectorExpr) listEffect {
	switch {
	case sinkMethods[f.Sel.Name]:
		return effectReads
	case f.Sel.Name == "Sanitize" && flow.madeBy(info, f.X, literal(flow.pgxIdentifier), 0):
		return effectReads
	case execReads[f.Sel.Name] && flow.madeBy(info, f.X, flow.execCommand, 0):
		return effectReads
	}
	return effectChanges
}

func (flow *goFlow) execCmdLiteral(lit *ast.CompositeLit) bool {
	selector, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Cmd" {
		return false
	}
	pkg := packageName(flow.program.infoAt(lit.Pos()), selector.X)
	return pkg != nil && pkg.Imported().Path() == "os/exec"
}

// execCommand says whether expr is an exec.Cmd literal or a call of os/exec's Command or
// CommandContext, each of which gives a new exec.Cmd.
func (flow *goFlow) execCommand(info *types.Info, expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		return flow.execCmdLiteral(e)
	case *ast.CallExpr:
		selector, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Command" && selector.Sel.Name != "CommandContext" {
			return false
		}
		pkg := packageName(info, selector.X)
		return pkg != nil && pkg.Imported().Path() == "os/exec"
	}
	return false
}

// literal gives the test madeBy reads for a composite literal is accepts.
func literal(is func(*ast.CompositeLit) bool) func(*types.Info, ast.Expr) bool {
	return func(_ *types.Info, e ast.Expr) bool {
		lit, ok := e.(*ast.CompositeLit)
		return ok && is(lit)
	}
}

// madeBy says whether expr is a value is accepts, its address, or a local variable the source
// assigns only such values.
func (flow *goFlow) madeBy(info *types.Info, expr ast.Expr, is func(*types.Info, ast.Expr) bool, depth int) bool {
	if depth > 8 {
		return false
	}
	switch e := ast.Unparen(expr).(type) {
	case *ast.UnaryExpr:
		return e.Op == token.AND && flow.madeBy(info, e.X, is, depth+1)
	case *ast.Ident:
		v, ok := info.Uses[e].(*types.Var)
		if !ok || v.IsField() || packageLevel(v) || len(flow.assigns[v.Origin()]) == 0 {
			return false
		}
		if _, param := flow.params[v.Origin()]; param {
			return false
		}
		for _, a := range flow.assigns[v.Origin()] {
			if a.how != assignValue || !flow.madeBy(flow.program.infoAt(a.expr.Pos()), a.expr, is, depth+1) {
				return false
			}
		}
		return true
	}
	return is(info, ast.Unparen(expr))
}

// outsideCall records a call of code the check cannot see, with its receiver if it has one.
func (flow *goFlow) outsideCall(info *types.Info, call *ast.CallExpr, recv ast.Expr, effect listEffect) {
	values := call.Args
	if recv != nil {
		values = append([]ast.Expr{recv}, call.Args...)
	}
	flow.outsideArgs = append(flow.outsideArgs, values...)
	for _, value := range values {
		switch effect {
		case effectKeeps:
			flow.escaping = append(flow.escaping, value)
		case effectChanges:
			flow.writes = append(flow.writes, listWrite{info: info, base: value, pos: call.Pos(), deep: true})
		}
	}
}

// builtinEffects records what a builtin call changes or creates.
func (flow *goFlow) builtinEffects(info *types.Info, fun ast.Expr, call *ast.CallExpr) {
	ident, ok := fun.(*ast.Ident)
	if !ok {
		return
	}
	elem := func(expr ast.Expr) types.Type {
		typed, ok := info.Types[expr]
		if !ok || typed.Type == nil {
			return nil
		}
		switch u := typed.Type.Underlying().(type) {
		case *types.Slice:
			return u.Elem()
		case *types.Chan:
			return u.Elem()
		case *types.Pointer:
			return u.Elem()
		}
		return nil
	}
	switch ident.Name {
	case "copy":
		if len(call.Args) == 2 {
			flow.writes = append(flow.writes, listWrite{info: info, base: call.Args[0], pos: call.Pos(), elem: true, from: call.Args[1]})
		}
	case "clear":
		if len(call.Args) == 1 {
			t := elem(call.Args[0])
			flow.writes = append(flow.writes, listWrite{info: info, base: call.Args[0], pos: call.Pos(), elem: true, zero: t})
			if t != nil {
				flow.zeroType(t, call.Pos())
			}
		}
	case "new":
		if t := elem(call); t != nil {
			flow.zeroType(t, call.Pos())
		}
	case "make":
		if len(call.Args) > 0 {
			if t := elem(call.Args[0]); t != nil {
				flow.zeroType(t, call.Pos())
			}
		}
	case "panic":
		flow.escaping = append(flow.escaping, call.Args...)
	case "append":
		if signature, ok := info.Types[fun].Type.(*types.Signature); ok && signature.Variadic() && !call.Ellipsis.IsValid() {
			if slice, ok := signature.Params().At(signature.Params().Len() - 1).Type().(*types.Slice); ok {
				for _, arg := range call.Args[1:] {
					flow.convert(info, slice.Elem(), arg, arg.Pos())
				}
			}
		}
	}
}

// convert records a value converted to an interface type: code the check cannot see can then hold
// it, as it can a value given to it directly.
func (flow *goFlow) convert(info *types.Info, target types.Type, value ast.Expr, pos token.Pos) {
	if target == nil || !isInterfaceType(target) {
		return
	}
	typed, ok := info.Types[value]
	if !ok || typed.Type == nil || typed.IsNil() || isInterfaceType(typed.Type) {
		return
	}
	flow.converted = append(flow.converted, value)
	flow.reach(typed.Type, pos)
}

func (flow *goFlow) reach(t types.Type, pos token.Pos) {
	flow.reachOutside(t, false, pos, map[types.Type]bool{}, flow.outside)
}

// structConversion records a conversion between two struct types that do not share their fields:
// the result's fields take values no assignment to them gives, and a pointer conversion lets each
// type's fields change through the other.
func (flow *goFlow) structConversion(info *types.Info, target types.Type, value ast.Expr, pos token.Pos) {
	typed, ok := info.Types[value]
	if !ok || typed.Type == nil {
		return
	}
	source := typed.Type
	pointer := false
	if t, ok := target.Underlying().(*types.Pointer); ok {
		s, ok := source.Underlying().(*types.Pointer)
		if !ok {
			return
		}
		target, source, pointer = t.Elem(), s.Elem(), true
	}
	ts, ok := target.Underlying().(*types.Struct)
	if !ok {
		return
	}
	ss, ok := source.Underlying().(*types.Struct)
	if !ok || ts.NumFields() == 0 || ts.NumFields() != ss.NumFields() || ts.Field(0).Origin() == ss.Field(0).Origin() {
		return
	}
	for field := range ts.Fields() {
		flow.convertedFields[field.Origin()] = pos
	}
	if pointer {
		for field := range ss.Fields() {
			flow.convertedFields[field.Origin()] = pos
		}
	}
}

// zeroType records a type whose zero value the source creates; zeroField a field a struct literal
// leaves unset.
func (flow *goFlow) zeroType(t types.Type, pos token.Pos) {
	if t != nil {
		flow.zeroTypes = append(flow.zeroTypes, typedAt{t: t, pos: pos})
	}
}

func (flow *goFlow) zeroField(field *types.Var, pos token.Pos) {
	if _, ok := flow.zeroFields[field.Origin()]; !ok {
		flow.zeroFields[field.Origin()] = pos
	}
	flow.zeroType(field.Type(), pos)
}

// expandZero gives each field of each type whose zero value the source creates its zero value, and
// those of the structs and arrays such a value holds.
func (flow *goFlow) expandZero() {
	seen := map[types.Type]bool{}
	queue := append([]typedAt(nil), flow.zeroTypes...)
	for len(queue) > 0 {
		item := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		t := types.Unalias(item.t)
		if seen[t] {
			continue
		}
		seen[t] = true
		switch u := t.(type) {
		case *types.TypeParam:
			for _, arg := range flow.typeArguments(u) {
				queue = append(queue, typedAt{t: arg, pos: item.pos})
			}
		case *types.Named:
			queue = append(queue, typedAt{t: u.Underlying(), pos: item.pos})
		case *types.Struct:
			for field := range u.Fields() {
				if _, ok := flow.zeroFields[field.Origin()]; !ok {
					flow.zeroFields[field.Origin()] = item.pos
				}
				queue = append(queue, typedAt{t: field.Type(), pos: item.pos})
			}
		case *types.Array:
			queue = append(queue, typedAt{t: u.Elem(), pos: item.pos})
		}
	}
}

// zeroOf gives a type's zero value: the empty string, the number 0, or an empty list, map or
// struct. A type parameter's is that of each type argument; an array's refuses.
func (flow *goFlow) zeroOf(t types.Type, pos token.Pos) originSet {
	if t == nil {
		return one(textAt("", pos))
	}
	if param, ok := types.Unalias(t).(*types.TypeParam); ok {
		values := originSet{}
		for _, arg := range flow.typeArguments(param) {
			values.add(flow.zeroOf(arg, pos))
		}
		return values
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsString != 0:
			return one(textAt("", pos))
		case u.Info()&types.IsInteger != 0:
			return one(origin{kind: numberOrigin, text: "0", pos: pos})
		}
	case *types.Slice, *types.Map, *types.Struct:
		return one(origin{kind: listOrigin, node: flow.emptyList(pos), pos: pos})
	case *types.Array:
		return unknownAt("the zero value of an array", pos)
	}
	return nil
}

// emptyList is a composite literal with no elements, which stands for an empty list, map or
// struct at pos; it is the same node each time.
func (flow *goFlow) emptyList(pos token.Pos) *ast.CompositeLit {
	lit, ok := flow.empties[pos]
	if !ok {
		lit = &ast.CompositeLit{Lbrace: pos, Rbrace: pos}
		flow.empties[pos] = lit
	}
	return lit
}

func (flow *goFlow) synthetic(node ast.Node) bool {
	lit, ok := node.(*ast.CompositeLit)
	return ok && flow.empties[lit.Lbrace] == lit
}

// gapZero gives the zero value a slice or array literal holds where its keys skip an index, or an
// array literal past its last element.
func (flow *goFlow) gapZero(o origin, pos token.Pos) originSet {
	lit, ok := o.node.(*ast.CompositeLit)
	if !ok || flow.synthetic(lit) {
		return nil
	}
	typed := flow.program.infoAt(lit.Pos()).Types[lit]
	if typed.Type == nil {
		return nil
	}
	switch u := typed.Type.Underlying().(type) {
	case *types.Slice:
		if keyed(o) {
			return flow.zeroOf(u.Elem(), pos)
		}
	case *types.Array:
		if keyed(o) || int64(len(lit.Elts)) < u.Len() {
			return flow.zeroOf(u.Elem(), pos)
		}
	}
	return nil
}

// settleEffects finishes what the walk recorded: each type parameter that reaches code the check
// cannot see by its type arguments, the values of fields such code can change as lists it writes,
// the values that go where the flow does not follow them, which writes are to lists the source
// made new, and the zero values of fields.
func (flow *goFlow) settleEffects() {
	// A type parameter's reach is resolved once for each way it reaches outside code: a type
	// argument that holds a type parameter whose arguments lead back to it queues it again, and
	// resolving it again marks nothing new.
	type reachKey struct {
		param     *types.TypeParam
		reference bool
		marks     uintptr
	}
	resolved := map[reachKey]bool{}
	for {
		flow.closeOutside(flow.outside)
		flow.closeOutside(flow.decoded)
		var pending []pendingReach
		for _, p := range flow.pendingReach {
			key := reachKey{p.param, p.reference, reflect.ValueOf(p.marks).Pointer()}
			if !resolved[key] {
				resolved[key] = true
				pending = append(pending, p)
			}
		}
		flow.pendingReach = nil
		if len(pending) == 0 {
			break
		}
		for _, p := range pending {
			for _, arg := range flow.typeArguments(p.param) {
				flow.reachOutside(arg, p.reference, p.pos, map[types.Type]bool{}, p.marks)
			}
		}
	}
	for field, owner := range flow.owners {
		_, outside := flow.outside[owner]
		_, decoded := flow.decoded[owner]
		if !outside && !decoded {
			continue
		}
		for _, a := range flow.assigns[field] {
			if a.how == assignValue {
				flow.writes = append(flow.writes, listWrite{info: flow.program.infoAt(a.expr.Pos()), base: a.expr, pos: a.pos, deep: true})
			}
		}
	}
	for _, assigns := range flow.assigns {
		addressed := false
		for _, a := range assigns {
			addressed = addressed || a.addressed
		}
		if !addressed {
			continue
		}
		for _, a := range assigns {
			if a.how == assignValue {
				flow.escaping = append(flow.escaping, a.expr)
			}
		}
	}
	for fn := range flow.asValue {
		for _, call := range flow.callers[fn] {
			flow.escaping = append(flow.escaping, call.Args...)
		}
	}
	for fnNode, rets := range flow.returns {
		if !flow.valueFunc(fnNode) {
			continue
		}
		for _, ret := range rets {
			flow.escaping = append(flow.escaping, ret.Results...)
		}
	}
	for i := range flow.writes {
		flow.writes[i].fresh = flow.isFresh(flow.writes[i].info, flow.writes[i].base, map[*types.Var]bool{})
	}
	flow.expandZero()
}

// valueFunc says whether a function is used as a value, so that calls the flow does not follow
// can give its parameters values and take its results.
func (flow *goFlow) valueFunc(fnNode ast.Node) bool {
	switch fn := fnNode.(type) {
	case *ast.FuncDecl:
		obj := flow.declared[fn]
		if obj == nil {
			return true
		}
		_, ok := flow.asValue[obj]
		return ok
	case *ast.FuncLit:
		if v := flow.litVars[fn]; v != nil {
			return flow.escapes[v]
		}
		return len(flow.litCalls[fn]) == 0
	}
	return true
}

// isFresh says whether expr is a list the source makes new: a literal, nil, make's, append's onto
// such a list, a function's that returns a new list, a slice of one, or a local variable each
// assignment gives such a list.
func (flow *goFlow) isFresh(info *types.Info, expr ast.Expr, seen map[*types.Var]bool) bool {
	switch e := ast.Unparen(expr).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.SliceExpr:
		return flow.isFresh(info, e.X, seen)
	case *ast.Ident:
		if isNil(info, e) {
			return true
		}
		obj := info.Uses[e]
		if obj == nil {
			obj = info.Defs[e]
		}
		v, ok := obj.(*types.Var)
		if !ok || v.IsField() || packageLevel(v) {
			return false
		}
		v = v.Origin()
		if _, param := flow.params[v]; param {
			return false
		}
		if seen[v] {
			return true
		}
		seen[v] = true
		if len(flow.assigns[v]) == 0 {
			return false
		}
		for _, a := range flow.assigns[v] {
			switch a.how {
			case assignZero:
			case assignValue:
				if !flow.isFresh(flow.program.infoAt(a.expr.Pos()), a.expr, seen) {
					return false
				}
			default:
				return false
			}
		}
		return true
	case *ast.CallExpr:
		fun := flow.callee(info, e.Fun)
		typed := info.Types[fun]
		switch {
		case typed.IsType():
			return len(e.Args) == 1 && flow.isFresh(info, e.Args[0], seen)
		case typed.IsBuiltin():
			ident, _ := fun.(*ast.Ident)
			switch {
			case ident == nil:
				return false
			case ident.Name == "make" || ident.Name == "new":
				return true
			case ident.Name == "append":
				return len(e.Args) > 0 && flow.isFresh(info, e.Args[0], seen)
			}
			return false
		}
		if selector, ok := fun.(*ast.SelectorExpr); ok {
			if pkg := packageName(info, selector.X); pkg != nil && info.Uses[selector.Sel] == nil {
				return freshResults[pkg.Imported().Path()+"."+selector.Sel.Name]
			}
		}
	}
	return false
}

// writtenLists gives the list and map literals some write can change after the literal, each at a
// place that writes it. A write through a value the check cannot resolve can reach every literal
// that went where the flow does not follow it.
func (flow *goFlow) writtenLists() originSet {
	return flow.writtenBy(false)
}

// writtenBy gives the literals writtenLists gives; other leaves out those that only element writes
// change, whose elements hold their literal's values and those storedValues gives. A literal that
// code the check cannot see can reach (a deep write, or an escaping value once a write goes through
// a value the check cannot resolve) is marked loose.
//
// The deep writes walk in the order of their places, and a walk stops at a literal an earlier walk
// reached: that walk marked the literal and each one it holds, at a place no later than this one.
// So each literal keeps the first place that can change it, which changed reports, and whether any
// deep write reaches it, which filled and changedOther read.
func (flow *goFlow) writtenBy(other bool) originSet {
	index := 0
	if other {
		index = 1
	}
	return flow.node(flowNode{what: nodeWritten, index: index}, func() originSet {
		found := originSet{}
		mark := func(values originSet, at token.Pos, deep bool) {
			for o := range values {
				if (o.kind == listOrigin || o.kind == seqOrigin) && o.node != nil && !flow.synthetic(o.node) {
					found[origin{kind: listOrigin, node: o.node, pos: at, loose: deep}] = struct{}{}
				}
			}
		}
		bases := make([]originSet, len(flow.writes))
		unknown := token.NoPos
		for i, w := range flow.writes {
			// A write through a value whose type can reach no list or map changes none.
			if !holdsContainer(exprType(w.info, w.base)) || debugByteBase(w.info, w.base) {
				continue
			}
			bases[i] = flow.eval(w.base, nil)
			if w.fresh || unknown != token.NoPos {
				continue
			}
			for o := range bases[i] {
				// A field that code the check cannot follow sets can hold any value the release
				// holds, as an unresolved value can; the marker of an element store is no base. A
				// deep write through such a value can reach any literal, as a shallow one can. The
				// marker the write's own & gives its variable stands for what this write stores
				// there, which its walk reads; a marker another & gives counts.
				if ownAddress(w, o) {
					continue
				}
				if o.kind == unknownOrigin && !softUnknown(o) || o.kind == outsideOrigin && o.loose {
					unknown = w.pos
					break
				}
			}
		}
		order := make([]int, len(flow.writes))
		for i := range order {
			order[i] = i
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(flow.writes[a].pos, flow.writes[b].pos) })
		walked := map[ast.Node]bool{}
		for _, i := range order {
			w := flow.writes[i]
			if other && w.elem {
				continue
			}
			if w.deep {
				mark(flow.reachFrom(bases[i], walked), w.pos, true)
				continue
			}
			mark(bases[i], w.pos, false)
		}
		if unknown != token.NoPos {
			// Each literal takes the same place here, so one walk from all of them gives what a walk
			// from each would.
			escaped := originSet{}
			for _, e := range flow.escaping {
				if holdsContainer(exprType(flow.program.infoAt(e.Pos()), e)) && !debugByteBase(flow.program.infoAt(e.Pos()), e) {
					escaped.add(flow.eval(e, nil))
				}
			}
			mark(flow.reachable(escaped), unknown, true)
		}
		return found
	})
}

// reachable gives each list and map literal values hold, and each one those literals hold: by
// their literals, by what an append writes into their room, and by what element writes store.
// The values maps.Values or slices.Values gives reach the list or map they come from, and the
// elements slices.Concat joins reach each list it joins.
func (flow *goFlow) reachable(values originSet) originSet {
	return flow.reachFrom(values, map[ast.Node]bool{})
}

// reachFrom gives what reachable gives, less the literals seen holds and those only they lead to; it
// adds each literal it gives to seen.
func (flow *goFlow) reachFrom(values originSet, seen map[ast.Node]bool) originSet {
	found := originSet{}
	queue := listsOf(values)
	for len(queue) > 0 {
		o := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[o.node] {
			continue
		}
		seen[o.node] = true
		found[origin{kind: listOrigin, node: o.node, pos: o.node.Pos()}] = struct{}{}
		// A map's keys are comparable, so they hold no list or map.
		queue = append(queue, listsOf(flow.storedValues(o, false))...)
		if o.kind == seqOrigin {
			call := o.node.(*ast.CallExpr)
			switch o.text {
			case "values":
				queue = append(queue, listsOf(flow.eval(call.Args[0], nil))...)
			case "concat":
				for _, arg := range call.Args {
					queue = append(queue, listsOf(flow.eval(arg, nil))...)
				}
			}
			continue
		}
		whole := o
		whole.offset = 0
		for _, item := range flow.listItems(whole, false) {
			queue = append(queue, listsOf(flow.eval(item, nil))...)
		}
		queue = append(queue, listsOf(flow.roomValues(whole))...)
	}
	return found
}

// listsOf gives the list and map literals of values, and the members of maps and lists that
// maps.Keys, maps.Values and slices.Values give, in the order sorted gives them.
func listsOf(values originSet) []origin {
	var found originSet
	for o := range values {
		if (o.kind == listOrigin || o.kind == seqOrigin) && o.node != nil {
			if found == nil {
				found = originSet{}
			}
			found[o] = struct{}{}
		}
	}
	return found.sorted()
}

// changed refuses a list or map literal that code can change after the literal: a store to an
// element through any name that holds it, a copy, sort or append into its room, or code the check
// cannot see.
func (flow *goFlow) changed(o origin, pos token.Pos) originSet {
	if o.kind != listOrigin && o.kind != seqOrigin || o.node == nil || flow.synthetic(o.node) {
		return nil
	}
	set := flow.writtenLists()
	if len(set) != flow.writtenSize {
		flow.writtenAt = map[ast.Node]token.Pos{}
		for w := range set {
			if at, ok := flow.writtenAt[w.node]; !ok || w.pos < at {
				flow.writtenAt[w.node] = w.pos
			}
		}
		flow.writtenSize = len(set)
	}
	at, ok := flow.writtenAt[o.node]
	if !ok {
		return nil
	}
	return unknownAt(fmt.Sprintf("a list or map that code at %s can change after its literal", flow.program.position(at)), pos)
}

// changedOther says whether a write other than an element write can change the literal of a list
// or map that changed gives.
func (flow *goFlow) changedOther(o origin) bool {
	if o.node == nil || flow.synthetic(o.node) {
		return false
	}
	set := flow.writtenBy(true)
	if len(set) != flow.otherSize {
		flow.otherNodes = map[ast.Node]bool{}
		for w := range set {
			flow.otherNodes[w.node] = true
		}
		flow.otherSize = len(set)
	}
	return flow.otherNodes[o.node]
}

// outsideKey keys an outside input that element writes write into, in storedValues.
type outsideKey struct {
	text string
	pos  token.Pos
}

// storeBase gives the key under which storedValues keeps what element writes put into o: a list
// or map literal's node, or an outside input's text and place. False for any other value.
func storeBase(o origin) (any, token.Pos, bool) {
	switch {
	case (o.kind == listOrigin || o.kind == seqOrigin) && o.node != nil:
		return o.node, o.node.Pos(), true
	case o.kind == outsideOrigin:
		return outsideKey{o.text, o.pos}, o.pos, true
	}
	return nil, token.NoPos, false
}

// softUnknown says whether o is the marker an element store gives the variable that holds a list or
// map, which storedValues stands for wherever the list is.
func softUnknown(o origin) bool {
	return o.kind == unknownOrigin && o.loose && o.text == elementSet
}

// holdsContainer says whether a value of type t can hold or reach a list, map, array or channel: an
// interface, a type parameter, a function or a type the check does not know can.
func holdsContainer(t types.Type) bool {
	return reachesType(t, func(t types.Type) bool {
		switch t.Underlying().(type) {
		case *types.Slice, *types.Array, *types.Chan, *types.Map:
			return true
		}
		return false
	}, map[types.Type]bool{})
}

// exprType gives the type info records for expr, nil when it records none.
func exprType(info *types.Info, expr ast.Expr) types.Type {
	if typed, ok := info.Types[expr]; ok {
		return typed.Type
	}
	return nil
}

// ownAddress says whether o is the marker the & that is w's base gives its variable: a deep write
// through &x stores into x only what the walk from x's values reads.
func ownAddress(w listWrite, o origin) bool {
	base, ok := ast.Unparen(w.base).(*ast.UnaryExpr)
	return w.deep && ok && base.Op == token.AND && o.kind == unknownOrigin && o.text == addressTaken && o.pos == base.Pos()
}

// storedValues gives what element writes can put into o: each value a store gives an element, or
// with keys each key it stores at, the elements of each list a copy copies in, and the zero value a
// delete or clear can leave.
func (flow *goFlow) storedValues(o origin, keys bool) originSet {
	base, at, ok := storeBase(o)
	if !ok {
		return nil
	}
	if _, stored := flow.storedBases()[storeKey(base)]; !stored {
		return nil
	}
	index := 0
	if keys {
		index = 1
	}
	return flow.node(flowNode{what: nodeStored, key: base, index: index, pos: at}, func() originSet {
		values := originSet{}
		for _, i := range flow.storedWrites(storeKey(base)) {
			w := flow.writes[i]
			switch {
			case w.value != nil && keys:
				values.add(flow.eval(w.key, nil))
			case w.value != nil:
				values.add(flow.eval(w.value, nil))
			case w.from != nil:
				values.add(flow.elements(flow.eval(w.from, nil), w.pos, keys))
			case w.zero != nil && !keys:
				values.add(flow.zeroOf(w.zero, w.pos))
			}
		}
		return values
	})
}

// storedBases gives the key of each list, map or outside input some element write writes into, as
// storeKey gives it, so that storedValues reads the writes only for those; and the same key with
// offset one more than the index in flow.writes of each element write that writes into it.
func (flow *goFlow) storedBases() originSet {
	return flow.node(flowNode{what: nodeStored, index: -1}, func() originSet {
		bases := originSet{}
		for i, w := range flow.writes {
			if !w.elem || debugByteBase(w.info, w.base) {
				continue
			}
			for b := range flow.eval(w.base, nil) {
				if key, _, ok := storeBase(b); ok {
					stored := storeKey(key)
					bases[stored] = struct{}{}
					stored.offset = i + 1
					bases[stored] = struct{}{}
				}
			}
		}
		return bases
	})
}

// storedWrites gives the index in flow.writes of each element write that writes into the key
// storeKey gives, in order, as storedBases gives them. It reads storedBases, and builds its map again
// each time that set grows.
func (flow *goFlow) storedWrites(stored origin) []int {
	set := flow.storedBases()
	if len(set) != flow.storedSize {
		flow.storedBy = map[origin][]int{}
		for o := range set {
			if o.offset > 0 {
				key := o
				key.offset = 0
				flow.storedBy[key] = append(flow.storedBy[key], o.offset-1)
			}
		}
		for _, writes := range flow.storedBy {
			slices.Sort(writes)
		}
		flow.storedSize = len(set)
	}
	return flow.storedBy[stored]
}

// storeKey gives the origin that stands for a key storeBase gives, in storedBases.
func storeKey(key any) origin {
	if outside, ok := key.(outsideKey); ok {
		return origin{kind: outsideOrigin, text: outside.text, pos: outside.pos}
	}
	return origin{kind: listOrigin, node: key.(ast.Node)}
}

// holdsBase says whether values hold a list, map or outside input that the marker of an element
// store can stand beside.
func holdsBase(values originSet) bool {
	for o := range values {
		if o.kind == listOrigin || o.kind == seqOrigin || o.kind == outsideOrigin {
			return true
		}
	}
	return false
}

// isMap says whether a list origin is a map, whose keys element stores can add to.
func (flow *goFlow) isMap(o origin) bool {
	expr, ok := o.node.(ast.Expr)
	if !ok {
		return false
	}
	typed, ok := flow.program.infoAt(expr.Pos()).Types[expr]
	if !ok || typed.Type == nil {
		return false
	}
	_, isMap := typed.Type.Underlying().(*types.Map)
	return isMap
}

// inPlace are the functions of packages outside the source that change which values a list's or
// map's elements hold and nothing else: true for one that can leave a zero value in an element.
var inPlace = map[string]bool{
	"slices.Sort": false, "slices.SortFunc": false, "slices.SortStableFunc": false, "slices.Reverse": false,
	"slices.Delete": true, "slices.DeleteFunc": true, "slices.Compact": true, "slices.CompactFunc": true,
	"sort.Strings": false, "sort.Ints": false, "sort.Float64s": false, "sort.Slice": false, "sort.SliceStable": false,
	"maps.DeleteFunc": false,
}

// elementWrite records a call of a function of a package outside the source that changes only
// which values the elements of the list or map it is given hold: an element write of its first
// argument, and of maps.Copy's first argument from its second, which it only reads. Any other
// argument goes where the check cannot see, as outsideCall records it. False for any other call.
func (flow *goFlow) elementWrite(info *types.Info, call *ast.CallExpr, path, name string) bool {
	if len(call.Args) == 0 || call.Ellipsis.IsValid() {
		return false
	}
	write := listWrite{info: info, base: call.Args[0], pos: call.Pos(), elem: true}
	rest := call.Args[1:]
	if zero, ok := inPlace[path+"."+name]; ok {
		if typed, ok := info.Types[call.Args[0]]; ok && typed.Type != nil && zero {
			if slice, ok := typed.Type.Underlying().(*types.Slice); ok {
				write.zero = slice.Elem()
			}
		}
	} else if path == "maps" && name == "Copy" && len(call.Args) == 2 {
		write.from, rest = call.Args[1], nil
	} else {
		return false
	}
	flow.writes = append(flow.writes, write)
	for _, arg := range rest {
		flow.writes = append(flow.writes, listWrite{info: info, base: arg, pos: call.Pos(), deep: true})
	}
	return true
}
