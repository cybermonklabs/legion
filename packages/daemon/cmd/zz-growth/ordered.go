package main

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

// reach is whether a statement of an unrolled loop runs in one iteration: never, maybe or always.
type reach uint8

const (
	reachNo reach = iota
	reachMaybe
	reachYes
)

func (r reach) not() reach { return reachYes - r }

// ending is how a statement can end: on to the next statement, out of the loop's iteration on a
// path that still reaches the read the fold serves (a continue or a break), or out of a statement
// inside the loop's body, as a break of a switch does. No bit set is a statement that ends only on
// paths that never reach that read, as a return does.
type ending uint8

const (
	endsOn ending = 1 << iota
	endsExit
	endsOut
)

func (e ending) reach() reach {
	switch {
	case e == endsOn:
		return reachYes
	case e&endsOn != 0:
		return reachMaybe
	}
	return reachNo
}

// then composes e with how what follows it ends, which runs only where e ends on.
func (e ending) then(next ending) ending {
	if e&endsOn == 0 {
		return e
	}
	return e&^endsOn | next
}

const (
	targetLoop = iota
	targetInner
	targetOuter
)

// iteration walks the body of an unrolled loop for one element: how far each statement runs, and
// whether a break can end the loop in this iteration. A condition the check computes from exact
// values (constants, the element's index, the element or a field its struct literal gives) takes
// only its own branch; any other takes either.
type iteration struct {
	flow    *goFlow
	info    *types.Info
	loop    *ast.RangeStmt
	label   token.Pos
	key     *types.Var
	value   *types.Var
	index   int
	item    ast.Expr
	reached map[ast.Node]reach
	stop    reach
	// loops counts the loops inside the body that hold the statement the walk reads now, and
	// breaks the switches, selects and loops.
	loops  int
	breaks int
}

func (it *iteration) list(stmts []ast.Stmt, at reach) ending {
	ends := endsOn
	for _, s := range stmts {
		ends = ends.then(it.stmt(s, min(at, ends.reach())))
	}
	return ends
}

func (it *iteration) stmt(s ast.Stmt, at reach) ending {
	switch s := s.(type) {
	case *ast.BlockStmt:
		return it.list(s.List, at)
	case *ast.LabeledStmt:
		return it.stmt(s.Stmt, at)
	case *ast.IfStmt:
		ends := endsOn
		if s.Init != nil {
			ends = it.stmt(s.Init, at)
		}
		start := min(at, ends.reach())
		cond := it.decide(s.Cond)
		then := it.list(s.Body.List, min(start, cond))
		other := endsOn
		if s.Else != nil {
			other = it.stmt(s.Else, min(start, cond.not()))
		}
		switch cond {
		case reachYes:
			return ends.then(then)
		case reachNo:
			return ends.then(other)
		}
		return ends.then(then | other)
	case *ast.BranchStmt:
		it.reached[s] = at
		return it.branch(s, at)
	case *ast.ReturnStmt:
		it.reached[s] = at
		return 0
	case *ast.SwitchStmt:
		return it.clauses(s.Init, nil, s.Body, at, true)
	case *ast.TypeSwitchStmt:
		return it.clauses(s.Init, s.Assign, s.Body, at, true)
	case *ast.SelectStmt:
		return it.clauses(nil, nil, s.Body, at, false)
	case *ast.ForStmt:
		ends := endsOn
		if s.Init != nil {
			ends = it.stmt(s.Init, at)
		}
		inner := min(at, ends.reach(), reachMaybe)
		it.loops, it.breaks = it.loops+1, it.breaks+1
		body := it.list(s.Body.List, inner)
		if s.Post != nil {
			it.stmt(s.Post, inner)
		}
		it.loops, it.breaks = it.loops-1, it.breaks-1
		return ends.then(endsOn | body&endsExit)
	case *ast.RangeStmt:
		it.loops, it.breaks = it.loops+1, it.breaks+1
		body := it.list(s.Body.List, min(at, reachMaybe))
		it.loops, it.breaks = it.loops-1, it.breaks-1
		return endsOn | body&endsExit
	}
	it.reached[s] = at
	return endsOn
}

// clauses walks a switch or select: each clause runs maybe, and the statement ends on unless every
// clause leaves the iteration. An open switch without a default runs no clause at all.
func (it *iteration) clauses(init, assign ast.Stmt, body *ast.BlockStmt, at reach, open bool) ending {
	ends := endsOn
	if init != nil {
		ends = it.stmt(init, at)
	}
	if assign != nil {
		ends = ends.then(it.stmt(assign, min(at, ends.reach())))
	}
	start := min(at, ends.reach(), reachMaybe)
	it.breaks++
	var out ending
	defaulted := false
	for _, clause := range body.List {
		var stmts []ast.Stmt
		switch c := clause.(type) {
		case *ast.CaseClause:
			defaulted = defaulted || c.List == nil
			stmts = c.Body
		case *ast.CommClause:
			defaulted = defaulted || c.Comm == nil
			if c.Comm != nil {
				it.stmt(c.Comm, start)
			}
			stmts = c.Body
		}
		e := it.list(stmts, start)
		if e&(endsOn|endsOut) != 0 {
			out |= endsOn
		}
		out |= e & endsExit
	}
	it.breaks--
	if open && !defaulted || len(body.List) == 0 {
		out |= endsOn
	}
	return ends.then(out)
}

// branch gives how a branch statement ends the iteration: a continue of the loop goes to the next
// element, a branch inside the body ends a statement there, and a break of the loop or a branch to
// a statement around it, a goto among them, can end the loop.
func (it *iteration) branch(s *ast.BranchStmt, at reach) ending {
	if s.Tok == token.FALLTHROUGH {
		return endsOut
	}
	switch it.target(s) {
	case targetInner:
		return endsOut
	case targetLoop:
		if s.Tok == token.CONTINUE {
			return endsExit
		}
	}
	it.stop = max(it.stop, at)
	return endsExit
}

func (it *iteration) target(s *ast.BranchStmt) int {
	if s.Tok == token.GOTO {
		return targetOuter
	}
	if s.Label == nil {
		if s.Tok == token.CONTINUE && it.loops > 0 || s.Tok == token.BREAK && it.breaks > 0 {
			return targetInner
		}
		return targetLoop
	}
	label, _ := it.info.Uses[s.Label].(*types.Label)
	switch {
	case label == nil:
		return targetOuter
	case it.label.IsValid() && label.Pos() == it.label:
		return targetLoop
	case within(label.Pos(), it.loop.Body):
		return targetInner
	}
	return targetOuter
}

// decide says whether cond is true in this iteration: yes or no where both sides of each comparison
// are exact, maybe otherwise.
func (it *iteration) decide(cond ast.Expr) reach {
	switch e := ast.Unparen(cond).(type) {
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return it.decide(e.X).not()
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND:
			return min(it.decide(e.X), it.decide(e.Y))
		case token.LOR:
			return max(it.decide(e.X), it.decide(e.Y))
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			x, okX := it.exact(e.X)
			y, okY := it.exact(e.Y)
			if !okX || !okY || x.Kind() != y.Kind() {
				break
			}
			switch x.Kind() {
			case constant.String, constant.Int:
			case constant.Bool:
				if e.Op != token.EQL && e.Op != token.NEQ {
					return reachMaybe
				}
			default:
				return reachMaybe
			}
			if constant.Compare(x, e.Op, y) {
				return reachYes
			}
			return reachNo
		}
	}
	if v, ok := it.exact(cond); ok && v.Kind() == constant.Bool {
		if constant.BoolVal(v) {
			return reachYes
		}
		return reachNo
	}
	return reachMaybe
}

// exact gives the value expr has in this iteration where the check knows it exactly: a constant,
// the element's index, or the element or a field of its struct literal that is a constant.
func (it *iteration) exact(expr ast.Expr) (constant.Value, bool) {
	expr = ast.Unparen(expr)
	if typed, ok := it.info.Types[expr]; ok && typed.Value != nil && typed.Value.Kind() != constant.Unknown {
		return typed.Value, true
	}
	switch e := expr.(type) {
	case *ast.Ident:
		v, _ := it.info.Uses[e].(*types.Var)
		switch {
		case v == nil:
		case it.key != nil && v.Origin() == it.key:
			return constant.MakeInt64(int64(it.index)), true
		case it.value != nil && v.Origin() == it.value:
			return it.flow.exactAt(it.item)
		}
	case *ast.SelectorExpr:
		if ident, ok := ast.Unparen(e.X).(*ast.Ident); ok && it.value != nil {
			if v, _ := it.info.Uses[ident].(*types.Var); v != nil && v.Origin() == it.value {
				return it.flow.exactField(it.info, e, it.item)
			}
		}
	case *ast.CallExpr:
		// A conversion from one string type to another keeps the value.
		if typed := it.info.Types[e.Fun]; typed.IsType() && len(e.Args) == 1 && isString(typed.Type) {
			if v, ok := it.exact(e.Args[0]); ok && v.Kind() == constant.String {
				return v, true
			}
		}
	}
	return nil, false
}

func (flow *goFlow) exactAt(expr ast.Expr) (constant.Value, bool) {
	typed, ok := flow.program.infoAt(expr.Pos()).Types[expr]
	if ok && typed.Value != nil && typed.Value.Kind() != constant.Unknown {
		return typed.Value, true
	}
	return nil, false
}

// exactField gives the field e selects of the struct literal item: the constant the literal gives
// it, or its zero value where the literal leaves it out, when only struct literals set that field.
func (flow *goFlow) exactField(info *types.Info, e *ast.SelectorExpr, item ast.Expr) (constant.Value, bool) {
	selection := info.Selections[e]
	lit, ok := ast.Unparen(item).(*ast.CompositeLit)
	if selection == nil || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 || !ok {
		return nil, false
	}
	field, ok := selection.Obj().(*types.Var)
	if !ok || !flow.literalOnly(field.Origin()) {
		return nil, false
	}
	field = field.Origin()
	litInfo := flow.program.infoAt(lit.Pos())
	typed := litInfo.Types[lit]
	if typed.Type == nil {
		return nil, false
	}
	fields, ok := typed.Type.Underlying().(*types.Struct)
	index := selection.Index()[0]
	if !ok || index >= fields.NumFields() || fields.Field(index).Origin() != field {
		return nil, false
	}
	for i, element := range lit.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok {
				if named, ok := litInfo.Uses[key].(*types.Var); ok && named.Origin() == field {
					return flow.exactAt(pair.Value)
				}
			}
		} else if i == index {
			return flow.exactAt(element)
		}
	}
	basic, ok := field.Type().Underlying().(*types.Basic)
	switch {
	case !ok:
	case basic.Info()&types.IsString != 0:
		return constant.MakeString(""), true
	case basic.Info()&types.IsInteger != 0:
		return constant.MakeInt64(0), true
	case basic.Info()&types.IsBoolean != 0:
		return constant.MakeBool(false), true
	}
	return nil, false
}

// literalOnly says whether only struct literals give a field values, so that the value a literal
// gives it holds wherever that literal goes.
func (flow *goFlow) literalOnly(field *types.Var) bool {
	if _, converted := flow.convertedFields[field]; converted {
		return false
	}
	for _, a := range flow.assigns[field] {
		if !a.literal {
			return false
		}
	}
	if owner := flow.owners[field]; owner != nil {
		_, outside := flow.outside[owner]
		_, decoded := flow.decoded[owner]
		if outside || decoded {
			return false
		}
	}
	return true
}

// rangeVariable gives the variable a range statement's key or value names, nil for none.
func rangeVariable(info *types.Info, expr ast.Expr) *types.Var {
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	obj := info.Defs[ident]
	if obj == nil {
		obj = info.Uses[ident]
	}
	if v, ok := obj.(*types.Var); ok {
		return v.Origin()
	}
	return nil
}

// loopLabel gives the place of the label of loop, which path holds, or no place.
func loopLabel(path []ast.Node, loop ast.Node) token.Pos {
	for i, node := range path {
		if node == loop && i > 0 {
			if labeled, ok := path[i-1].(*ast.LabeledStmt); ok && labeled.Stmt == loop {
				return labeled.Label.Pos()
			}
		}
	}
	return token.NoPos
}

// boundList gives the list literal a call binds a parameter to, when the call's argument can be
// only that literal, whole, and the function assigns the parameter nothing.
func (flow *goFlow) boundList(v *types.Var, env flowEnv) *ast.CompositeLit {
	if _, param := flow.params[v]; !param || len(flow.assigns[v]) > 0 {
		return nil
	}
	set := env[v]
	if len(set) != 1 {
		return nil
	}
	for o := range set {
		lit, ok := o.node.(*ast.CompositeLit)
		if o.kind == listOrigin && ok && !o.loose && o.offset == 0 && o.text == "" && !flow.synthetic(lit) {
			return lit
		}
	}
	return nil
}

// builtinCall says whether node is a call of the builtin function name.
func (flow *goFlow) builtinCall(node ast.Node, name string) (*ast.CallExpr, bool) {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	ident, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || ident.Name != name {
		return nil, false
	}
	file := flow.program.fileset.File(call.Pos())
	if file == nil || flow.program.ofFile[file] == nil {
		return nil, false
	}
	_, builtin := flow.program.infoAt(call.Pos()).Uses[ident].(*types.Builtin)
	return call, builtin
}

// roomy says whether a list origin's node can be a list with room past its length: the result of
// an append, or a list make gives a capacity.
func (flow *goFlow) roomy(node ast.Node) bool {
	if _, ok := flow.builtinCall(node, "append"); ok {
		return true
	}
	call, ok := flow.builtinCall(node, "make")
	return ok && len(call.Args) == 3
}

func isStringList(t types.Type) bool {
	slice, ok := t.Underlying().(*types.Slice)
	return ok && isString(slice.Elem())
}

// The strings of a sequence, a list of strings the check reads in order beyond a literal's, are in
// its origin's text: their number, then each one after a NUL.
func isSequence(o origin) bool { return o.kind == listOrigin && o.text != "" }

func (flow *goFlow) sequence(call *ast.CallExpr, texts []string) (origin, bool) {
	size := 0
	for _, text := range texts {
		if strings.ContainsRune(text, 0) {
			return origin{}, false
		}
		size += len(text) + 1
	}
	if size > maxText {
		return origin{}, false
	}
	encoded := strconv.Itoa(len(texts))
	for _, text := range texts {
		encoded += "\x00" + text
	}
	return origin{kind: listOrigin, node: call, text: encoded, pos: call.Pos()}, true
}

func sequenceTexts(o origin) []string {
	count, rest, _ := strings.Cut(o.text, "\x00")
	n, _ := strconv.Atoi(count)
	texts := []string{}
	if n > 0 {
		texts = strings.Split(rest, "\x00")
	}
	if o.offset >= len(texts) {
		return []string{}
	}
	return texts[max(o.offset, 0):]
}

// textProducts gives each list of strings exprs can give, one string for each expression in order,
// false past maxStrings lists or for a value that is no string.
func (flow *goFlow) textProducts(exprs []ast.Expr, env flowEnv) ([][]string, bool) {
	sequences := [][]string{{}}
	for _, expr := range exprs {
		texts, rest := flow.textsOf(flow.eval(expr, env), expr.Pos(), false)
		if len(rest) > 0 || len(sequences)*len(texts) > maxStrings {
			return nil, false
		}
		var next [][]string
		for _, prefix := range sequences {
			for _, text := range texts {
				next = append(next, append(slices.Clone(prefix), text.(string)))
			}
		}
		sequences = next
	}
	return sequences, true
}

// listTexts gives the strings a list holds in order where the check reads them so: a sequence, or
// a list literal no code changes. False for any other list.
func (flow *goFlow) listTexts(o origin, pos token.Pos) ([][]string, bool) {
	switch {
	case o.kind != listOrigin || o.loose || flow.changed(o, pos) != nil:
		return nil, false
	case isSequence(o):
		return [][]string{sequenceTexts(o)}, true
	case keyed(o):
		return nil, false
	}
	if _, ok := o.node.(*ast.CompositeLit); !ok {
		return nil, false
	}
	return flow.textProducts(flow.listItems(o, false), nil)
}

// appendSequence gives, in order, the strings an append of strings gives: one a builder of a list
// makes, v = append(v, ...), whose list before it each step gives, or one onto a list literal the
// call writes. Each list the base can hold is extended by each list the call can append. It declines,
// and the append is read loose, past maxStrings lists, for a value that is no string, or when an
// append that is not the builder's own can write into the room past the length of a list it made.
func (flow *goFlow) appendSequence(call *ast.CallExpr, env flowEnv) (originSet, bool) {
	info := flow.program.infoAt(call.Pos())
	if typed := info.Types[call]; typed.Type == nil || !isStringList(typed.Type) {
		return nil, false
	}
	var bases [][]string
	switch base := ast.Unparen(call.Args[0]).(type) {
	case *ast.CompositeLit:
		if keyed(origin{node: base}) {
			return nil, false
		}
		sequences, ok := flow.textProducts(base.Elts, env)
		if !ok {
			return nil, false
		}
		bases = sequences
	default:
		v := flow.listAppends[call]
		self, ok := flow.selves[v]
		if v == nil || !ok {
			return nil, false
		}
		values, ok := env[self]
		if !ok || values == nil || !flow.ownAppends(v) {
			return nil, false
		}
		for o := range values {
			switch {
			case o.kind == listOrigin && flow.synthetic(o.node):
				bases = append(bases, []string{})
			case isSequence(o) && !o.loose && flow.listAppends[o.node.(*ast.CallExpr)] == v:
				bases = append(bases, sequenceTexts(o))
			default:
				return nil, false
			}
		}
	}
	var tails [][]string
	if call.Ellipsis.IsValid() {
		if len(call.Args) != 2 {
			return nil, false
		}
		for o := range flow.eval(call.Args[1], env) {
			texts, ok := flow.listTexts(o, call.Pos())
			if !ok {
				return nil, false
			}
			tails = append(tails, texts...)
		}
	} else {
		sequences, ok := flow.textProducts(call.Args[1:], env)
		if !ok {
			return nil, false
		}
		tails = sequences
	}
	if len(bases)*len(tails) > maxStrings {
		return nil, false
	}
	found := originSet{}
	for _, base := range bases {
		for _, tail := range tails {
			o, ok := flow.sequence(call, append(slices.Clone(base), tail...))
			if !ok {
				return nil, false
			}
			found[o] = struct{}{}
		}
	}
	return found, true
}

// listAppend records v = append(v, ...) for a local list of strings v, in the function that
// declares v, as a candidate step of a builder of a list.
func (flow *goFlow) listAppend(info *types.Info, n *ast.AssignStmt, stack []ast.Node) {
	if n.Tok != token.ASSIGN || len(n.Lhs) != 1 || len(n.Rhs) != 1 {
		return
	}
	v := localVar(info, n.Lhs[0])
	call, ok := flow.builtinCall(ast.Unparen(n.Rhs[0]), "append")
	if v == nil || !ok || len(call.Args) == 0 || !isStringList(v.Type()) || !within(v.Pos(), enclosingFunc(stack)) {
		return
	}
	if base := localVar(info, call.Args[0]); base == v {
		flow.listAppends[call] = v
	}
}

// settleListBuilders makes a builder of each local list of strings whose every assignment is its
// declaration's zero value or empty literal, or an append onto itself that listAppend recorded,
// and whose address no code takes.
func (flow *goFlow) settleListBuilders() {
	calls := map[*types.Var]bool{}
	for _, v := range flow.listAppends {
		calls[v] = true
	}
	for v := range calls {
		ok := true
		for _, a := range flow.assigns[v] {
			lit, empty := ast.Unparen(a.expr).(*ast.CompositeLit)
			call, appends := a.expr.(*ast.CallExpr)
			switch {
			case a.addressed:
				ok = false
			case a.how == assignZero:
			case a.how == assignValue && empty && len(lit.Elts) == 0:
			case a.how == assignValue && appends && flow.listAppends[call] == v:
			default:
				ok = false
			}
		}
		if ok {
			flow.builders[v], flow.listBuilders[v] = true, true
		}
	}
	for call, v := range flow.listAppends {
		if !flow.listBuilders[v] {
			delete(flow.listAppends, call)
		}
	}
}

// ownAppends says whether only v's own builder steps append onto lists v's builder steps made:
// another append onto one, say through a saved copy, writes into the room past its length, which a
// later list of v's shares.
func (flow *goFlow) ownAppends(v *types.Var) bool {
	into := flow.appendedInto()
	for call, owner := range flow.listAppends {
		if owner != v {
			continue
		}
		for _, other := range into[call.Pos()] {
			if flow.listAppends[other] != v {
				return false
			}
		}
	}
	return true
}

// looseList gives each list a builder of a list can hold anywhere, loose: a read the fold cannot
// place in order sees its elements in no order.
func (flow *goFlow) looseList(v *types.Var) originSet {
	return flow.node(flowNode{what: nodeVariable, key: v, index: 1, pos: v.Pos()}, func() originSet {
		values := originSet{}
		for _, a := range flow.assigns[v] {
			for o := range flow.assignedIn(a, nil) {
				if o.kind == listOrigin {
					o.loose = true
				}
				values[o] = struct{}{}
			}
		}
		return values
	})
}

// unordered is what a fold gives where it cannot place a builder's steps in order: a builder of a
// list's loose lists, and for a string, a refusal for why.
func (flow *goFlow) unordered(v *types.Var, why string, pos token.Pos) originSet {
	if flow.listBuilders[v] {
		return flow.looseList(v)
	}
	return unknownAt(why, pos)
}

// appendedInto gives, by the place of the call that made it, each list with room past its length
// (an append's result, or a list make gives a capacity) and each append that can write into that
// room, its own included.
func (flow *goFlow) appendedInto() map[token.Pos][]*ast.CallExpr {
	set := flow.node(flowNode{what: nodeAppended}, func() originSet {
		found := originSet{}
		for _, call := range flow.appendCalls {
			if debugByteBase(flow.program.infoAt(call.Pos()), call.Args[0]) {
				continue
			}
			for o := range flow.eval(call.Args[0], nil) {
				if o.kind == listOrigin && o.node != nil && flow.roomy(o.node) {
					found[origin{kind: listOrigin, node: call, pos: o.node.Pos()}] = struct{}{}
				}
			}
		}
		return found
	})
	if len(set) != flow.appendedSize {
		flow.appended = map[token.Pos][]*ast.CallExpr{}
		for o := range set {
			flow.appended[o.pos] = append(flow.appended[o.pos], o.node.(*ast.CallExpr))
		}
		flow.appendedSize = len(set)
	}
	return flow.appended
}

// roomValues gives each value an append can write into the room past the length of a loose list
// that has room, where a reader of another append onto the same list sees it. A list's room is a
// node, so that lists whose appends fill each other's room reach a fixed point, and each list's
// room is read once a round.
func (flow *goFlow) roomValues(o origin) originSet {
	if !o.loose || o.node == nil || !flow.roomy(o.node) {
		return originSet{}
	}
	return union(flow.node(flowNode{what: nodeRoom, key: o.node, pos: o.node.Pos()}, func() originSet {
		room := originSet{}
		for _, call := range flow.appendedInto()[o.node.Pos()] {
			if !call.Ellipsis.IsValid() {
				for _, arg := range call.Args[1:] {
					room.add(flow.item(arg))
				}
			} else if len(call.Args) == 2 {
				room.add(flow.elements(flow.eval(call.Args[1], nil), call.Pos(), false))
			}
		}
		return room
	}))
}

// makeAt is a local variable a statement sets to a list make gives, in a block.
type makeAt struct {
	v     *types.Var
	stmt  *ast.AssignStmt
	block *ast.BlockStmt
	fn    ast.Node
}

// fillAt is a store v[i] = e, a statement of the body of a range whose key is i.
type fillAt struct {
	stmt *ast.AssignStmt
	loop *ast.RangeStmt
}

// listFill records v := make(...) and v[i] = e, where i is the key of the range whose body holds
// the store, for filled.
func (flow *goFlow) listFill(info *types.Info, n *ast.AssignStmt, stack []ast.Node) {
	if len(n.Lhs) != 1 || len(n.Rhs) != 1 || len(stack) < 2 {
		return
	}
	block, ok := stack[len(stack)-2].(*ast.BlockStmt)
	if !ok {
		return
	}
	if call, ok := flow.builtinCall(ast.Unparen(n.Rhs[0]), "make"); ok && (n.Tok == token.DEFINE || n.Tok == token.ASSIGN) {
		if v := localVar(info, n.Lhs[0]); v != nil && len(call.Args) == 2 {
			flow.makes[call] = makeAt{v: v, stmt: n, block: block, fn: enclosingFunc(stack)}
		}
		return
	}
	index, ok := ast.Unparen(n.Lhs[0]).(*ast.IndexExpr)
	if n.Tok != token.ASSIGN || !ok || len(stack) < 3 {
		return
	}
	loop, ok := stack[len(stack)-3].(*ast.RangeStmt)
	v := localVar(info, index.X)
	if !ok || loop.Body != block || v == nil || loop.Key == nil {
		return
	}
	if key := rangeVariable(info, loop.Key); key != nil && rangeVariable(info, ast.Unparen(index.Index)) == key {
		flow.fillStores[v] = append(flow.fillStores[v], fillAt{stmt: n, loop: loop})
	}
}

// settleFills drops the unknown an element store gives a list a loop fills by index, v := make(...)
// and for i, x := range L { v[i] = e }, where that store is v's only element store and the make
// v's only other assignment. filled reads such a list in order where it can place the store before
// the read; any other read of the list refuses, since the store stays a write of it.
func (flow *goFlow) settleFills() {
	for v, fills := range flow.fillStores {
		if len(fills) != 1 {
			continue
		}
		store := fills[0].stmt.Pos()
		made, stores, other := 0, 0, 0
		for _, a := range flow.assigns[v] {
			call, isCall := ast.Unparen(a.expr).(*ast.CallExpr)
			switch {
			case a.how == assignUnknown && a.why == elementSet && a.pos == store && !a.addressed:
				stores++
			case a.how == assignValue && isCall && flow.makes[call].v == v:
				made++
			default:
				other++
			}
		}
		if made == 1 && stores == 1 && other == 0 {
			flow.assigns[v] = slices.DeleteFunc(slices.Clone(flow.assigns[v]), func(a flowAssignment) bool {
				return a.how == assignUnknown && a.pos == store
			})
		}
	}
}

// filled gives, in order, the elements of a list make sizes to the length of a list literal and a
// range over that literal then sets, each by its index, before the read at pos: v := make([]T,
// len(L)) and for i, x := range L { v[i] = e } in one block, with no branch in the loop's body and
// no other write that reaches the list. Each element is e with i and x bound to that element's.
func (flow *goFlow) filled(o origin, pos token.Pos) ([]originSet, bool) {
	call, ok := flow.builtinCall(o.node, "make")
	if o.kind != listOrigin || o.loose || isSequence(o) || !ok || len(call.Args) != 2 || o.offset != 2 {
		return nil, false
	}
	made, ok := flow.makes[call]
	if !ok || len(flow.assigns[made.v]) != 1 || flow.assigns[made.v][0].addressed || len(flow.fillStores[made.v]) != 1 || flow.jumps[made.fn] {
		return nil, false
	}
	fill := flow.fillStores[made.v][0]
	loop := fill.loop
	at, after := slices.Index(made.block.List, ast.Stmt(made.stmt)), slices.Index(made.block.List, ast.Stmt(loop))
	if at < 0 || after <= at || !within(pos, made.block) || pos < loop.End() {
		return nil, false
	}
	info := flow.program.infoAt(call.Pos())
	size, ok := flow.builtinCall(ast.Unparen(call.Args[1]), "len")
	if !ok || len(size.Args) != 1 || !sameVar(info, size.Args[0], loop.X) {
		return nil, false
	}
	items, ok := flow.unrollItems(loop, nil)
	if !ok {
		return nil, false
	}
	branches := false
	ast.Inspect(loop.Body, func(node ast.Node) bool {
		switch node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BranchStmt:
			branches = true
		}
		return !branches
	})
	if branches {
		return nil, false
	}
	key, value := rangeVariable(info, loop.Key), rangeVariable(info, loop.Value)
	for _, v := range []*types.Var{key, value} {
		for _, a := range flow.assigns[v] {
			if v != nil && a.expr != loop.X {
				return nil, false
			}
		}
	}
	for w := range flow.writtenLists() {
		// Code the check cannot see that reaches the list can change it anywhere.
		if w.node == ast.Node(call) && (w.loose || !within(w.pos, fill.stmt)) {
			return nil, false
		}
	}
	elements := make([]originSet, len(items))
	for i, item := range items {
		env := flowEnv{key: one(origin{kind: numberOrigin, text: strconv.Itoa(i), pos: item.Pos()})}
		if value != nil {
			env[value] = flow.eval(item, nil)
		}
		elements[i] = flow.eval(fill.stmt.Rhs[0], env)
	}
	return elements, true
}

// sameVar says whether a and b name the same variable, of the package or by a package's name.
func sameVar(info *types.Info, a, b ast.Expr) bool {
	name := func(expr ast.Expr) *types.Var {
		switch e := ast.Unparen(expr).(type) {
		case *ast.Ident:
			v, _ := info.Uses[e].(*types.Var)
			return v
		case *ast.SelectorExpr:
			if packageName(info, e.X) != nil {
				v, _ := info.Uses[e.Sel].(*types.Var)
				return v
			}
		}
		return nil
	}
	x, y := name(a), name(b)
	return x != nil && y != nil && x.Origin() == y.Origin()
}

// ordered gives the elements of a list the check reads in order beyond a literal's: a sequence, and
// a list a loop fills by index. A sequence code can change after the append that made it refuses.
func (flow *goFlow) ordered(o origin, pos token.Pos) ([]originSet, originSet, bool) {
	if isSequence(o) && !o.loose {
		if written := flow.changed(o, pos); written != nil {
			return nil, written, true
		}
		var elements []originSet
		for _, text := range sequenceTexts(o) {
			elements = append(elements, one(textAt(text, o.pos)))
		}
		return elements, nil, true
	}
	if elements, ok := flow.filled(o, pos); ok {
		return elements, nil, true
	}
	return nil, nil, false
}

// looseElements gives the elements of a loose list: a loose sequence's strings, or the arguments of
// the append that made it, with whatever an append can write into its room.
func (flow *goFlow) looseElements(o origin, pos token.Pos) originSet {
	found := flow.roomValues(o)
	if isSequence(o) {
		for _, text := range sequenceTexts(o) {
			found[textAt(text, o.pos)] = struct{}{}
		}
		return found
	}
	found.add(flow.gapZero(o, pos))
	for _, item := range flow.listItems(o, false) {
		found.add(flow.item(item))
	}
	return found
}

// productsOf gives each list of strings elements can give, one string for each in order, false past
// maxStrings lists, adding each value that is no string to rest.
func (flow *goFlow) productsOf(elements []originSet, pos token.Pos, rest originSet) ([][]string, bool) {
	sequences := [][]string{{}}
	for _, values := range elements {
		texts, more := flow.textsOf(values, pos, false)
		rest.add(more)
		if len(sequences)*len(texts) > maxStrings {
			return nil, false
		}
		var next [][]string
		for _, prefix := range sequences {
			for _, text := range texts {
				next = append(next, append(slices.Clone(prefix), text.(string)))
			}
		}
		sequences = next
	}
	return sequences, true
}
