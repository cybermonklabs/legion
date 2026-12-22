package bus

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// censusOriginKind is how the context that reaches a give-up call is made, as the census reads the
// source of the function the call stands in (contextOrigin). Only originCallerBound proves that a
// write under that call ends with its caller.
type censusOriginKind int

const (
	// originUnknown: the census cannot trace the context to how it is made: a call or a helper it
	// does not resolve, a field or a value it does not read, or a context made only from itself.
	originUnknown censusOriginKind = iota
	// originCallerBound: a context.Context parameter of a function the call stands in, or a
	// context made from one that still ends when it ends.
	originCallerBound
	// originRoot: made from context.Background() or context.TODO(), under any bound.
	originRoot
	// originDetachedUnbounded: context.WithoutCancel of a caller's context, with no timeout or
	// deadline set after the detachment.
	originDetachedUnbounded
	// originDetachedBounded: context.WithoutCancel of a caller's context, bounded by a timeout or a
	// deadline set after the detachment.
	originDetachedBounded
)

var censusOriginNames = [...]string{"originUnknown", "originCallerBound", "originRoot", "originDetachedUnbounded", "originDetachedBounded"}

func (k censusOriginKind) String() string { return censusOriginNames[k] }

// censusOriginRank orders the kinds for joining the ways one context may be made, apart from their
// declared order: one way that starts at a root makes the context a root's, one the census cannot
// trace makes it unknown, and only a context every way makes from its caller's is its caller's.
var censusOriginRank = [...]int{originCallerBound: 0, originDetachedBounded: 1, originDetachedUnbounded: 2, originUnknown: 3, originRoot: 4}

// censusContextOrigin is the kind of a context and the derivation that decided it, with its place.
type censusContextOrigin struct {
	kind   censusOriginKind
	reason string
}

// censusOriginValue is what the census has read of one context so far: nothing (set false), as for
// a definition read again while it is being read, or an origin.
type censusOriginValue struct {
	set    bool
	origin censusContextOrigin
}

func censusOrigin(kind censusOriginKind, reason string) censusOriginValue {
	return censusOriginValue{set: true, origin: censusContextOrigin{kind: kind, reason: reason}}
}

// join is v or w, whichever ranks higher (censusOriginRank); a value with nothing read is no way
// at all.
func (v censusOriginValue) join(w censusOriginValue) censusOriginValue {
	switch {
	case !v.set:
		return w
	case !w.set:
		return v
	case censusOriginRank[w.origin.kind] > censusOriginRank[v.origin.kind]:
		return w
	}
	return v
}

// detached is v with its cancellation taken off at where (context.WithoutCancel): a context made
// from its caller's no longer ends with it, and a root or an unknown context stays what it was.
func (v censusOriginValue) detached(where string) censusOriginValue {
	if !v.set {
		return v
	}
	switch v.origin.kind {
	case originCallerBound, originDetachedBounded, originDetachedUnbounded:
		return censusOrigin(originDetachedUnbounded, "context.WithoutCancel at "+where)
	}
	return v
}

// bounded is v under a timeout or a deadline set at where: a detached context becomes a bounded
// one, and every other kind stays what it was.
func (v censusOriginValue) bounded(where string) censusOriginValue {
	if v.set && v.origin.kind == originDetachedUnbounded {
		return censusOrigin(originDetachedBounded, v.origin.reason+", bounded at "+where)
	}
	return v
}

// censusContextDerivations are the functions of package context that make a context from the
// context they are given first, by whether the context they make is bounded by a timeout or a
// deadline of its own. Each ends when that context ends.
var censusContextDerivations = map[string]bool{
	"WithCancel": false, "WithCancelCause": false, "WithValue": false,
	"WithTimeout": true, "WithTimeoutCause": true, "WithDeadline": true, "WithDeadlineCause": true,
}

// censusClockDerivations are the methods of the repository's clock interfaces (internal/clock's
// Clock, Timeouts and Bounded) that make a context bounded on that clock from the context they are
// given first. Clock's contract says each ends when that context ends.
var (
	censusClockDerivations = map[string]bool{"WithTimeout": true, "WithTimeoutCause": true, "WithDeadline": true}
	censusClockInterfaces  = map[string]bool{"Clock": true, "Timeouts": true, "Bounded": true}
)

// censusFrame binds the parameters of a function the census reads as a helper, one whose returned
// context reaches a give-up call (a function or a method of the module, or a function literal a
// local is declared with): each parameter to what its argument at the call is. fn is that function,
// and literal says it is a function literal, whose captured variables its parent frame binds. A
// parameter no frame binds is one of the functions the give-up call stands in.
type censusFrame struct {
	fn      ast.Node
	literal bool
	params  map[*ast.Object]censusOriginValue
	parent  *censusFrame
	key     string
}

func (f *censusFrame) bound(obj *ast.Object) (censusOriginValue, bool) {
	for ; f != nil; f = f.parent {
		if v, ok := f.params[obj]; ok {
			return v, true
		}
	}
	return censusOriginValue{}, false
}

func (f *censusFrame) id() string {
	if f == nil {
		return ""
	}
	return f.key
}

// declaring is the frame among f and its parents that lit was declared in: the innermost literal
// frame whose literal holds lit, or the first frame of a declared function. A literal that calls
// itself is so read in the frame it was declared in, not in a frame of its own call, so its frames
// do not nest without end.
func (f *censusFrame) declaring(lit *ast.FuncLit) *censusFrame {
	for ; f != nil; f = f.parent {
		if !f.literal || f.fn != ast.Node(lit) && censusHolds(f.fn, lit.Pos()) {
			return f
		}
	}
	return nil
}

// censusDef is one place a variable is given a value: a parameter, receiver or result (a field;
// at, the variable's place among the field's names), an assignment or a declaration (at, its place
// on the left-hand side), or another statement that declares it (a range clause).
type censusDef struct {
	node ast.Node
	at   int
}

type censusOriginKey struct {
	node  ast.Node
	index int
	frame string
}

// censusOrigins reads how one context is made: each definition or helper result it reads is kept
// (memo), read at most once a round (read holds the round it was last read in), and read again in
// later rounds until no round changes one, so a definition that reaches itself around a loop or a
// recursive helper settles at the ways it starts from. defs keeps each variable's definitions.
type censusOrigins struct {
	c       *censusModule
	memo    map[censusOriginKey]censusOriginValue
	active  map[censusOriginKey]bool
	read    map[censusOriginKey]int
	round   int
	frames  map[string]*censusFrame
	defs    map[censusDefsKey][]censusDef
	changed bool
}

// censusDefsKey is a variable in the declaration whose definitions of it defsOf found.
type censusDefsKey struct {
	root ast.Node
	obj  *ast.Object
}

// censusOriginRounds bounds the rounds of contextOrigin: each round that changes anything raises
// some kept value's rank, so a read of n values settles within 5n rounds; one that has not settled
// by then is unknown.
const censusOriginRounds = 100

// contextOrigin is how expr, the context given to a give-up call at at, standing in scope in, is
// made: from a context parameter of a function the call stands in (originCallerBound; for a
// function literal, literalParam), and through a local, an assignment (= or :=, read where it
// stands, so ctx, cancel := context.WithTimeout(ctx, d) reads the parameter), a function literal a
// local is declared with, or a function or method of the module that returns it. A function of
// package context or a clock method of internal/clock derives it from the context it is given
// first; WithoutCancel detaches it, and only a timeout or a deadline set after that bounds it
// again. Every way a variable may hold when the call is reached is joined (censusOriginRank):
// each definition before it, each inside a function literal, which can run at any time, each
// anywhere for a variable the literal holding the call captured, each later one inside a loop
// holding both, and every one in a declaration with a goto; a variable whose address is taken is
// unknown. A zero value (a declaration with no value, a named result) gives no context, so it adds
// nothing, and a context made only from itself or a zero value is unknown.
func (c *censusModule) contextOrigin(in censusScope, expr ast.Expr, at token.Pos) censusContextOrigin {
	o := &censusOrigins{c: c, memo: map[censusOriginKey]censusOriginValue{}, active: map[censusOriginKey]bool{}, read: map[censusOriginKey]int{}, frames: map[string]*censusFrame{}, defs: map[censusDefsKey][]censusDef{}}
	var v censusOriginValue
	for range censusOriginRounds {
		o.changed = false
		o.round++
		v = o.expr(in, expr, 0, at, nil)
		if !o.changed {
			if !v.set {
				return censusContextOrigin{originUnknown, c.text(expr) + " at " + c.at(expr) + " is made only from itself or a zero value"}
			}
			return v.origin
		}
	}
	return censusContextOrigin{originUnknown, "the census's read of " + c.text(expr) + " at " + c.at(expr) + " did not settle"}
}

// expr is how x, standing at at in scope in and read in frame f, is made; index selects a result
// of a call that returns more than one.
func (o *censusOrigins) expr(in censusScope, x ast.Expr, index int, at token.Pos, f *censusFrame) censusOriginValue {
	switch x := x.(type) {
	case *ast.ParenExpr:
		return o.expr(in, x.X, index, at, f)
	case *ast.Ident:
		return o.ident(in, x, at, f)
	case *ast.CallExpr:
		return o.call(in, x, index, at, f)
	}
	return censusOrigin(originUnknown, o.c.text(x)+" at "+o.c.at(x)+" is neither a parameter, a local nor a call the census reads")
}

// ident joins every definition of the variable x names that may reach at.
func (o *censusOrigins) ident(in censusScope, x *ast.Ident, at token.Pos, f *censusFrame) censusOriginValue {
	c := o.c
	if x.Obj == nil || x.Obj.Kind != ast.Var {
		return censusOrigin(originUnknown, x.Name+" at "+c.at(x)+" is no parameter or local variable")
	}
	root := o.root(in, at)
	decl, _ := x.Obj.Decl.(ast.Node)
	if root == nil || decl == nil || decl.Pos() < root.Pos() || decl.Pos() >= root.End() {
		return censusOrigin(originUnknown, x.Name+" at "+c.at(x)+" is a variable of the package, which any function may assign")
	}
	var v censusOriginValue
	for _, d := range o.defsOf(root, x.Obj) {
		if o.reaches(root, d, decl, at) {
			v = v.join(o.def(in, d, x.Obj, f))
		}
	}
	return v
}

// root is the declaration at stands in: in's function, or the declaration of in's file at the top
// level of which at stands, as a function literal in a package variable's value does.
func (o *censusOrigins) root(in censusScope, at token.Pos) ast.Node {
	if in.fn != nil {
		return in.fn
	}
	file := o.c.fset.File(at)
	if file == nil {
		return nil
	}
	parsed := o.c.parsed[file.Name()]
	if parsed == nil {
		return nil
	}
	for _, decl := range parsed.Decls {
		if decl.Pos() <= at && at < decl.End() {
			return decl
		}
	}
	return nil
}

// defsOf is each place in root that gives obj a value, an &obj that lets any later write give it
// one included, read once for each variable.
func (o *censusOrigins) defsOf(root ast.Node, obj *ast.Object) []censusDef {
	key := censusDefsKey{root: root, obj: obj}
	if defs, ok := o.defs[key]; ok {
		return defs
	}
	defs := []censusDef{}
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for at, name := range field.Names {
				if name.Obj == obj {
					defs = append(defs, censusDef{node: field, at: at})
				}
			}
		}
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			fields(n.Recv)
		case *ast.FuncType:
			fields(n.Params)
			fields(n.Results)
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if name, ok := lhs.(*ast.Ident); ok && name.Obj == obj {
					defs = append(defs, censusDef{node: n, at: i})
				}
			}
		case *ast.ValueSpec:
			for i, name := range n.Names {
				if name.Obj == obj {
					defs = append(defs, censusDef{node: n, at: i})
				}
			}
		case *ast.RangeStmt:
			for _, x := range []ast.Expr{n.Key, n.Value} {
				if name, ok := x.(*ast.Ident); ok && name.Obj == obj {
					defs = append(defs, censusDef{node: n})
				}
			}
		case *ast.UnaryExpr:
			if name, ok := n.X.(*ast.Ident); ok && n.Op == token.AND && name.Obj == obj {
				defs = append(defs, censusDef{node: n})
			}
		}
		return true
	})
	o.defs[key] = defs
	return defs
}

// reaches reports whether d, a definition in root of the variable declared at decl, may give the
// variable the value it holds at at: a parameter's and an &obj's always; any other before at; one
// inside a function literal that does not hold at, which can run at any time; any one when at
// stands in a function literal that captured the variable; one after at inside a loop holding
// both; and any one in a declaration with a goto, which can loop as a for does.
func (o *censusOrigins) reaches(root ast.Node, d censusDef, decl ast.Node, at token.Pos) bool {
	switch d.node.(type) {
	case *ast.Field, *ast.UnaryExpr:
		return true
	}
	if d.node.End() <= at {
		return true
	}
	defLit, useLit := censusInnermostLit(root, d.node.Pos()), censusInnermostLit(root, at)
	if defLit != nil && !censusHolds(defLit, at) || useLit != nil && !censusHolds(useLit, decl.Pos()) {
		return true
	}
	looped := false
	ast.Inspect(root, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			looped = looped || censusHolds(n, at) && censusHolds(n, d.node.Pos())
		case *ast.BranchStmt:
			looped = looped || n.Tok == token.GOTO
		}
		return !looped
	})
	return looped
}

// censusInnermostLit is the innermost function literal in root that holds at, nil when none does.
func censusInnermostLit(root ast.Node, at token.Pos) *ast.FuncLit {
	var lit *ast.FuncLit
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil || !censusHolds(n, at) {
			return false
		}
		if found, ok := n.(*ast.FuncLit); ok {
			lit = found
		}
		return true
	})
	return lit
}

func censusHolds(n ast.Node, at token.Pos) bool { return n.Pos() <= at && at < n.End() }

// def is how d gives obj its value, read in frame f, each definition read once a round.
func (o *censusOrigins) def(in censusScope, d censusDef, obj *ast.Object, f *censusFrame) censusOriginValue {
	return o.kept(censusOriginKey{node: d.node, index: d.at, frame: f.id()}, func() censusOriginValue { return o.defValue(in, d, obj, f) })
}

// kept reads value for key once a round, joining what it reads with what earlier rounds read of
// it, and answers what is kept so far for a key read again in the same round or while it is
// being read.
func (o *censusOrigins) kept(key censusOriginKey, value func() censusOriginValue) censusOriginValue {
	if o.active[key] || o.read[key] == o.round {
		return o.memo[key]
	}
	o.active[key] = true
	read := value()
	delete(o.active, key)
	o.read[key] = o.round
	old := o.memo[key]
	joined := old.join(read)
	if joined.set != old.set || joined.origin.kind != old.origin.kind {
		o.changed = true
	}
	o.memo[key] = joined
	return joined
}

func (o *censusOrigins) defValue(in censusScope, d censusDef, obj *ast.Object, f *censusFrame) censusOriginValue {
	c := o.c
	switch n := d.node.(type) {
	case *ast.Field:
		if v, ok := f.bound(obj); ok {
			return v
		}
		lit, position, role := o.fieldOf(in, n, d.at)
		switch {
		case role == "result":
			// A named result starts as the zero value, a nil context, which no write is sent under.
			return censusOriginValue{}
		case role != "param":
			return censusOrigin(originUnknown, obj.Name+" at "+c.at(n)+" is a receiver")
		}
		if pkg, name := c.namedType(in, n.Type); pkg != "context" || name != "Context" {
			return censusOrigin(originUnknown, obj.Name+" at "+c.at(n)+" is a parameter of type "+c.text(n.Type))
		}
		if lit != nil {
			return o.literalParam(in, lit, position, obj, f)
		}
		return censusOrigin(originCallerBound, "the context parameter "+obj.Name+" at "+c.at(n))
	case *ast.AssignStmt:
		switch {
		case n.Tok != token.DEFINE && n.Tok != token.ASSIGN:
			return censusOrigin(originUnknown, obj.Name+" is assigned with "+n.Tok.String()+" at "+c.at(n))
		case len(n.Lhs) == len(n.Rhs):
			return o.expr(in, n.Rhs[d.at], 0, n.Pos(), f)
		case len(n.Rhs) == 1:
			return o.expr(in, n.Rhs[0], d.at, n.Pos(), f)
		}
	case *ast.ValueSpec:
		switch {
		case len(n.Values) == len(n.Names):
			return o.expr(in, n.Values[d.at], 0, n.Pos(), f)
		case len(n.Values) == 1:
			return o.expr(in, n.Values[0], d.at, n.Pos(), f)
		case len(n.Values) == 0:
			// The zero value, a nil context, as for a named result.
			return censusOriginValue{}
		}
	}
	return censusOrigin(originUnknown, obj.Name+" is given a value at "+c.at(d.node)+" that the census does not read")
}

// fieldOf says what field is in the declaration it stands in: "param", "result" or "receiver", and
// for a parameter of a function literal that literal and the parameter's place among the literal's
// parameters, at being the name's place in field.
func (o *censusOrigins) fieldOf(in censusScope, field *ast.Field, at int) (*ast.FuncLit, int, string) {
	root := o.root(in, field.Pos())
	if root == nil {
		return nil, 0, "receiver"
	}
	var lit *ast.FuncLit
	position, role := 0, "receiver"
	ast.Inspect(root, func(n ast.Node) bool {
		var typ *ast.FuncType
		switch n := n.(type) {
		case *ast.FuncLit:
			typ = n.Type
		case *ast.FuncDecl:
			typ = n.Type
		default:
			return role == "receiver"
		}
		if typ.Results != nil && slices.Contains(typ.Results.List, field) {
			role = "result"
		}
		if typ.Params == nil {
			return role == "receiver"
		}
		count := 0
		for _, f := range typ.Params.List {
			if f == field {
				position, role = count+at, "param"
				if found, ok := n.(*ast.FuncLit); ok {
					lit = found
				}
			}
			count += max(1, len(f.Names))
		}
		return role == "receiver"
	})
	return lit, position, role
}

// literalParam is what the function literal lit is given at its parameter position wherever its
// declaration calls it: lit itself called (as go and defer call it), and each call of a local
// assigned lit. A local copied to another local is unknown, since the census does not follow the
// copy. Where lit, or such a local, is handed on in any other way (as a callback's argument, a
// field's value or a result), the function it is handed to calls it with a context the census
// does not read, which is read as the caller's: it is made above the function the give-up call
// stands in.
func (o *censusOrigins) literalParam(in censusScope, lit *ast.FuncLit, position int, obj *ast.Object, f *censusFrame) censusOriginValue {
	c := o.c
	root := o.root(in, lit.Pos())
	handedOn := censusOrigin(originCallerBound, "the context parameter "+obj.Name+" of the function literal at "+c.at(lit)+", which its declaration hands on")
	argument := func(call *ast.CallExpr) censusOriginValue {
		if position < len(call.Args) {
			return o.expr(in, call.Args[position], 0, call.Pos(), f)
		}
		return censusOrigin(originUnknown, c.text(call)+" at "+c.at(call)+" gives no argument for "+obj.Name)
	}
	var v censusOriginValue
	locals := map[*ast.Object]bool{}
	// seen holds the uses of lit's locals read as more than a hand-on: calls, and the names a
	// definition assigns.
	seen := map[*ast.Ident]bool{}
	assigned := func(lhs, rhs ast.Expr) {
		name, local := lhs.(*ast.Ident)
		switch value := censusCallee(rhs).(type) {
		case *ast.FuncLit:
			if value == lit && local && name.Obj != nil {
				locals[name.Obj], seen[name] = true, true
			}
		case *ast.Ident:
			if locals[value.Obj] && local {
				seen[value] = true
				v = v.join(censusOrigin(originUnknown, value.Name+", which holds the function literal at "+c.at(lit)+", is copied at "+c.at(rhs)+" to "+name.Name+", which the census does not follow"))
			}
		}
	}
	// Twice, so a copy written before the literal's own assignment is read too.
	for range 2 {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for i := range n.Rhs {
						assigned(n.Lhs[i], n.Rhs[i])
					}
				}
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i := range n.Values {
						assigned(n.Names[i], n.Values[i])
					}
				}
			}
			return true
		})
	}
	called := false
	ast.Inspect(root, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := censusCallee(call.Fun).(type) {
		case *ast.FuncLit:
			if fun == lit {
				v, called = v.join(argument(call)), true
			}
		case *ast.Ident:
			if locals[fun.Obj] {
				seen[fun] = true
				v = v.join(argument(call))
			}
		}
		return true
	})
	handed := !called && len(locals) == 0
	ast.Inspect(root, func(n ast.Node) bool {
		if name, ok := n.(*ast.Ident); ok && locals[name.Obj] && !seen[name] {
			handed = true
		}
		return true
	})
	if handed {
		v = v.join(handedOn)
	}
	return v
}

// call is how the result index of call is made: a context function's or a clock method's
// derivation, the context clock.WithShownDeadline shows (a view of the context it is given, with
// no bound of its own), or what a helper returns.
func (o *censusOrigins) call(in censusScope, call *ast.CallExpr, index int, at token.Pos, f *censusFrame) censusOriginValue {
	c := o.c
	where := c.at(call)
	first := func() censusOriginValue {
		if len(call.Args) == 0 {
			return censusOrigin(originUnknown, c.text(call)+" at "+where+" is given no context")
		}
		return o.expr(in, call.Args[0], 0, at, f)
	}
	switch fun := censusCallee(call.Fun).(type) {
	case *ast.SelectorExpr:
		if path, ok := censusPackagePath(fun.X, in.imports); ok {
			if path == "context" {
				name := fun.Sel.Name
				bounding, derives := censusContextDerivations[name]
				switch {
				case name == "Background" || name == "TODO":
					return censusOrigin(originRoot, "context."+name+"() at "+where)
				case index != 0:
				case name == "WithoutCancel":
					return first().detached(where)
				case derives && bounding:
					return first().bounded(where)
				case derives:
					return first()
				}
				return censusOrigin(originUnknown, "context."+name+" at "+where+" makes no context the census reads")
			}
			dir, mod := c.moduleDir(path)
			if !mod {
				return censusOrigin(originUnknown, c.text(fun)+" at "+where+" is a function of another module, "+path)
			}
			if dir == "internal/clock" && fun.Sel.Name == "WithShownDeadline" {
				return first()
			}
			return o.helpers(in, call, dir, fun.Sel.Name, "", index, at, f)
		}
		pkg, name := c.expressionType(in, fun.X, map[ast.Node]bool{})
		dir, mod := c.moduleDir(pkg)
		switch {
		case !mod || name == "":
			return censusOrigin(originUnknown, c.text(fun)+" at "+where+" is a method of a value the census cannot type")
		case dir == "internal/clock" && censusClockInterfaces[name]:
			if index != 0 || !censusClockDerivations[fun.Sel.Name] {
				return censusOrigin(originUnknown, c.text(fun)+" at "+where+" makes no context the census reads")
			}
			return first().bounded(where)
		}
		return o.helpers(in, call, dir, fun.Sel.Name, name, index, at, f)
	case *ast.Ident:
		if fun.Obj != nil && fun.Obj.Kind == ast.Var {
			return o.literalHelpers(in, call, fun, index, at, f)
		}
		if fun.Obj == nil || fun.Obj.Kind == ast.Fun {
			if in.dir == "internal/clock" && fun.Name == "WithShownDeadline" {
				return first()
			}
			return o.helpers(in, call, in.dir, fun.Name, "", index, at, f)
		}
	}
	return censusOrigin(originUnknown, c.text(call)+" at "+where+" is a call the census does not resolve")
}

// helpers joins what each function named name declared in package dir returns at index, or each
// method of that name of the type receiver declared there, called as call.
func (o *censusOrigins) helpers(in censusScope, call *ast.CallExpr, dir, name, receiver string, index int, at token.Pos, f *censusFrame) censusOriginValue {
	c := o.c
	p := c.packages[dir]
	var files []string
	if p != nil {
		files = p.funcs[name]
		if receiver != "" {
			files = p.methods[name]
		}
	}
	var v censusOriginValue
	read := false
	for _, path := range files {
		file, err := c.file(path)
		if err != nil {
			continue
		}
		scope := censusScope{dir: dir, imports: c.importsOf(file)}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || (fn.Recv != nil) != (receiver != "") {
				continue
			}
			if fn.Recv != nil {
				if _, got := c.namedType(scope, fn.Recv.List[0].Type); got != receiver {
					continue
				}
			}
			if fn.Body == nil {
				continue
			}
			read = true
			scope.fn = fn
			v = v.join(o.returned(in, scope, call, fn, fn.Type, fn.Body, nil, index, at, f))
		}
	}
	if !read {
		what := "no function " + name
		if receiver != "" {
			what = "no method " + receiver + "." + name
		}
		return censusOrigin(originUnknown, c.text(call.Fun)+" at "+c.at(call)+" calls "+what+" with a body declared in package "+dir)
	}
	return v
}

// literalHelpers joins what each function literal the local fun is given returns at index; a
// definition of fun that is not a function literal leaves the call unknown.
func (o *censusOrigins) literalHelpers(in censusScope, call *ast.CallExpr, fun *ast.Ident, index int, at token.Pos, f *censusFrame) censusOriginValue {
	c := o.c
	root := o.root(in, at)
	if root == nil {
		return censusOrigin(originUnknown, fun.Name+" at "+c.at(fun)+" is a function value the census cannot read")
	}
	var v censusOriginValue
	read := false
	for _, d := range o.defsOf(root, fun.Obj) {
		var value ast.Expr
		switch n := d.node.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				value = n.Rhs[d.at]
			}
		case *ast.ValueSpec:
			if len(n.Values) == 0 {
				// A nil function, which a call never returns a context from.
				continue
			}
			if len(n.Values) == len(n.Names) {
				value = n.Values[d.at]
			}
		}
		lit, ok := value.(*ast.FuncLit)
		if !ok {
			return censusOrigin(originUnknown, fun.Name+" at "+c.at(fun)+" is given a value at "+c.at(d.node)+" that is no function literal")
		}
		read = true
		v = v.join(o.returned(in, in, call, lit, lit.Type, lit.Body, f.declaring(lit), index, at, f))
	}
	if !read {
		return censusOrigin(originUnknown, fun.Name+" at "+c.at(fun)+" is a function value the census cannot read")
	}
	return v
}

// returned is what the function fn of type typ and body body, read in scope, returns at index when
// called as call, standing at at in scope in and read in frame f: its parameters of type
// context.Context are bound to their arguments, its others to nothing the census reads, in a frame
// whose parent is parent (the frame a function literal was declared in, nil for a declared
// function). A bare return reads the named result at index where it stands; a body that returns
// nothing is unknown.
func (o *censusOrigins) returned(in, scope censusScope, call *ast.CallExpr, fn ast.Node, typ *ast.FuncType, body *ast.BlockStmt, parent *censusFrame, index int, at token.Pos, f *censusFrame) censusOriginValue {
	c := o.c
	params := map[*ast.Object]censusOriginValue{}
	var kinds []string
	position := 0
	for _, field := range typ.Params.List {
		names := field.Names
		if len(names) == 0 {
			names = []*ast.Ident{nil}
		}
		pkg, name := c.namedType(scope, field.Type)
		for _, param := range names {
			v := censusOrigin(originUnknown, "a parameter of type "+c.text(field.Type))
			if pkg == "context" && name == "Context" {
				if position < len(call.Args) {
					v = o.expr(in, call.Args[position], 0, at, f)
				} else {
					v = censusOrigin(originUnknown, c.text(call)+" at "+c.at(call)+" gives no argument for a context parameter")
				}
			}
			if param != nil && param.Obj != nil {
				params[param.Obj] = v
			}
			kind := "-"
			if v.set {
				kind = v.origin.kind.String()
			}
			kinds = append(kinds, kind)
			position++
		}
	}
	key := strconv.Itoa(int(fn.Pos())) + "(" + strings.Join(kinds, ",") + ")|" + parent.id()
	frame := o.frames[key]
	if frame == nil {
		_, literal := fn.(*ast.FuncLit)
		frame = &censusFrame{fn: fn, literal: literal, params: params, parent: parent, key: key}
		o.frames[key] = frame
	}
	var results []*ast.Ident
	if typ.Results != nil {
		for _, field := range typ.Results.List {
			if len(field.Names) == 0 {
				results = append(results, nil)
			}
			results = append(results, field.Names...)
		}
	}
	return o.kept(censusOriginKey{node: fn, index: index, frame: key}, func() censusOriginValue {
		var v censusOriginValue
		returns := 0
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				returns++
				switch {
				case len(n.Results) == 0 && index < len(results) && results[index] != nil:
					v = v.join(o.ident(scope, results[index], n.Pos(), frame))
				case len(n.Results) == 0:
					v = v.join(censusOrigin(originUnknown, "a bare return at "+c.at(n)+" of no named result at "+strconv.Itoa(index)))
				case len(n.Results) == 1 && len(results) > 1:
					v = v.join(o.expr(scope, n.Results[0], index, n.Pos(), frame))
				case index < len(n.Results):
					v = v.join(o.expr(scope, n.Results[index], 0, n.Pos(), frame))
				default:
					v = v.join(censusOrigin(originUnknown, "a return at "+c.at(n)+" with no result "+c.text(n.Results[0])))
				}
			}
			return true
		})
		if returns == 0 {
			return censusOrigin(originUnknown, "the function at "+c.at(fn)+" returns nothing")
		}
		return v
	})
}

// namedType resolves a named type in its declaring file; pointer and generic wrappers do not
// change the package and name. Anonymous types have no name.
func (c *censusModule) namedType(in censusScope, typ ast.Expr) (string, string) {
	if star, ok := typ.(*ast.StarExpr); ok {
		return c.namedType(in, star.X)
	}
	switch typ := censusCallee(typ).(type) {
	case *ast.Ident:
		return c.importPath(in.dir), typ.Name
	case *ast.SelectorExpr:
		if pkg, ok := censusPackagePath(typ.X, in.imports); ok {
			return pkg, typ.Sel.Name
		}
	}
	return "", ""
}

// expressionType follows the declarations that give x its type, without building the module.
// Each expression is followed once, so recursive declarations cannot loop.
func (c *censusModule) expressionType(in censusScope, x ast.Expr, seen map[ast.Node]bool) (string, string) {
	if x == nil || seen[x] {
		return "", ""
	}
	seen[x] = true
	switch x := censusCallee(x).(type) {
	case *ast.Ident:
		typ, value := censusDeclared(x)
		if typ != nil {
			return c.namedType(in, typ)
		}
		if value != nil {
			return c.expressionType(in, value, seen)
		}
		if x.Obj != nil {
			if decl, ok := x.Obj.Decl.(*ast.AssignStmt); ok && len(decl.Rhs) == 1 {
				if call, ok := decl.Rhs[0].(*ast.CallExpr); ok {
					for at, lhs := range decl.Lhs {
						if lhs == x || c.text(lhs) == x.Name {
							return c.resultType(in, call, at, seen)
						}
					}
				}
			}
		}
	case *ast.UnaryExpr:
		return c.expressionType(in, x.X, seen)
	case *ast.StarExpr:
		return c.expressionType(in, x.X, seen)
	case *ast.CompositeLit:
		return c.namedType(in, x.Type)
	case *ast.CallExpr:
		return c.resultType(in, x, 0, seen)
	case *ast.SelectorExpr:
		pkg, name := c.expressionType(in, x.X, seen)
		dir, local := c.moduleDir(pkg)
		if !local || c.packages[dir] == nil {
			break
		}
		for _, path := range c.packages[dir].files {
			file, err := c.file(path)
			if err != nil {
				continue
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range gen.Specs {
					spec, ok := spec.(*ast.TypeSpec)
					if !ok || spec.Name.Name != name {
						continue
					}
					st, ok := spec.Type.(*ast.StructType)
					if !ok {
						continue
					}
					scope := censusScope{dir: dir, imports: c.importsOf(file)}
					for _, field := range st.Fields.List {
						for _, fieldName := range field.Names {
							if fieldName.Name == x.Sel.Name {
								return c.namedType(scope, field.Type)
							}
						}
						if _, embedded := c.namedType(scope, field.Type); len(field.Names) == 0 && embedded == x.Sel.Name {
							return c.namedType(scope, field.Type)
						}
					}
				}
			}
		}
	}
	return "", ""
}

// resultType is the named type of result at of call, resolved through its function declaration.
func (c *censusModule) resultType(in censusScope, call *ast.CallExpr, at int, seen map[ast.Node]bool) (string, string) {
	dir, name, receiver := in.dir, "", ""
	switch fun := censusCallee(call.Fun).(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
		pkg, imported := censusPackagePath(fun.X, in.imports)
		if !imported {
			pkg, receiver = c.expressionType(in, fun.X, seen)
		}
		var local bool
		if dir, local = c.moduleDir(pkg); !local {
			return "", ""
		}
	default:
		return "", ""
	}
	p := c.packages[dir]
	if p == nil {
		return "", ""
	}
	files := p.funcs[name]
	if receiver != "" {
		files = p.methods[name]
	}
	for _, path := range files {
		file, err := c.file(path)
		if err != nil {
			continue
		}
		scope := censusScope{dir: dir, imports: c.importsOf(file)}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || fn.Type.Results == nil || (fn.Recv != nil) != (receiver != "") {
				continue
			}
			if fn.Recv != nil {
				if _, got := c.namedType(scope, fn.Recv.List[0].Type); got != receiver {
					continue
				}
			}
			index := 0
			for _, result := range fn.Type.Results.List {
				count := max(1, len(result.Names))
				if at >= index && at < index+count {
					return c.namedType(scope, result.Type)
				}
				index += count
			}
		}
	}
	return "", ""
}
