//go:build !race

// The census is static, as the copy-lock guard whose graph it reads is: it reads the module's
// source, so the race detector adds nothing to it.

package api

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// eventModelPackage is the package that declares model.Event, whose Type field is an event's type.
const eventModelPackage = "github.com/sjawhar/envoy/internal/dispatch/model"

// TestEveryEventTypeDispatchWritesIsAContractType holds contracts.DispatchEventTypes, the list
// packages/contracts generates, to every type the Dispatch server can give an event it appends. An
// event feed's exclude_types is read against that list (parseEventExcludeTypes), and the keyword
// fill sorts every type on it (textversions), so a type the server writes and the list lacks is a
// type no reader of the feed can leave out.
//
// Every row of the event log is appended by events.Broker (TestOnlyTheBrokerInsertsEvents), from a
// model.Event. So the census reads, in every package the copy-lock guard's graph type-checks (the
// Dispatch server and the module's packages it imports), each place that sets model.Event's Type: a
// key of a struct literal, or an assignment. It follows each value back to the strings it can hold:
//
//   - a string literal or a string constant;
//   - a variable or a struct field, through every value the source stores in it: an assignment, a
//     declaration, a key of a struct literal, or a range over a literal;
//   - a parameter of a declared function or method, through the argument of each call of it, a call
//     of an interface method the copy-lock graph resolves to it (lockGraph.funcTargets) included;
//   - the result of a call of a declared function, through each value it returns;
//   - a conversion, through its operand, and a concatenation, through both of its operands.
//
// A value of any other shape - a call of a function of another module, a read of a map, an element
// of a slice the source builds at run time, a parameter of a function literal or of a function the
// source also uses as a value, a parameter of a function no call in the source reaches (one only
// another module calls, through an interface it implements) - is a fault the census names by its
// place, so no writer of these shapes passes unseen: follow the new shape here, or set the type
// from a constant. The census does not see a value written through a pointer (a row's Scan into
// &v), which is no store, nor an element of a slice literal written without its keys and without
// its type (`[]T{{"a.b"}}`), which names no field; no writer on this tree sets a type either way.
// Where a call in the source reaches a method, the census follows the calls it indexes and no
// other: it does not see an argument another module passes to the method through an interface, a
// call through a method value of an interface method (f := i.M; f(x)), or a call through an
// interface of a method of a generic type or of a type declared in a function, which
// lockGraph.funcTargets does not resolve. Nor does it see what a concatenation onto a variable's
// own value adds: for t = t + ".x" it finds t's other values alone (t += ".x" is a fault).
//
// The empty string is no type: a writer that only takes an event owner's lock may build an event
// with none (owner.event("", ...) before events.Broker.LockOwners), and never appends it.
//
// TestTheEventTypeCensusFollowsEveryShape is the census's control: a census that lost a shape, or
// that stopped reporting what it cannot follow, would pass here while it saw fewer writers.
func TestEveryEventTypeDispatchWritesIsAContractType(t *testing.T) {
	t.Parallel()
	census := writtenEventTypes(t)
	if len(census.faults) > 0 {
		t.Errorf("the census cannot follow %d values the server sets an event's type from:\n\t%s",
			len(census.faults), strings.Join(census.faults, "\n\t"))
	}
	if len(census.types) == 0 {
		t.Fatal("the census finds no event type the server writes: it read nothing, which is no pass")
	}
	for _, written := range slices.Sorted(maps.Keys(census.types)) {
		if !slices.Contains(contracts.DispatchEventTypes, written) {
			t.Errorf("Dispatch writes %s (%s), which contracts.DispatchEventTypes does not list: add the type, "+
				"with its payload, to the DispatchEvent union and to EVENT_TYPE_MEMBERS in packages/contracts, "+
				"and run `bun run gen:go` there", written, strings.Join(census.types[written], "; "))
		}
	}
}

// TestTheEventTypeCensusFollowsEveryShape holds the census to one writer of each shape it follows,
// by the place that sets the type and the place its string comes from: if a refactor hid a shape
// from the census, the census would pass by seeing nothing of it.
func TestTheEventTypeCensusFollowsEveryShape(t *testing.T) {
	t.Parallel()
	census := writtenEventTypes(t)
	for _, want := range []struct {
		shape, eventType, setIn, from string
	}{
		{"a string literal in a struct literal", "access_group.changed",
			"internal/dispatch/access/store.go", "internal/dispatch/access/store.go"},
		{"a constant of another package", "github_repository.invalidated",
			"internal/dispatch/delivery/github_authority.go", "internal/dispatch/delivery/github_authority.go"},
		{"a local variable, through a parameter", "issue.closed",
			"internal/dispatch/api/owner.go", "internal/dispatch/api/issue_patch.go"},
		{"a struct field, through two parameters", "issue.claimed",
			"internal/dispatch/api/owner.go", "internal/dispatch/api/issue_claim.go"},
		{"a struct field set in an assignment of several values", "comment.delivery",
			"internal/dispatch/outbox/role_expiry_notices.go", "internal/dispatch/outbox/role_expiry_notices.go"},
		{"a constant, through a parameter of a function of the same package", "document.retired",
			"internal/dispatch/docs/ask_blocks.go", "internal/dispatch/docs/retire.go"},
	} {
		found := census.types[want.eventType]
		if !slices.ContainsFunc(found, func(at string) bool {
			return strings.HasPrefix(at, "set at "+want.setIn+":") && strings.Contains(at, " from "+want.from+":")
		}) {
			t.Errorf("the census finds %s %v, not set in %s from %s: it no longer follows %s",
				want.eventType, found, want.setIn, want.from, want.shape)
		}
	}
	// The fault branch: a call of a function of another module, the first fmt.Sprintf of the
	// server's source, holds no string the census can follow, so following it is one fault.
	switch {
	case census.probeAt == "":
		t.Error("the server's source holds no fmt.Sprintf call to probe the census's faults with")
	case len(census.probe.faults) != 1 || len(census.probe.texts) != 0:
		t.Errorf("following the fmt.Sprintf call at %s finds %v and the faults %v, want one fault and no "+
			"string: the census no longer reports a value it cannot follow", census.probeAt, census.probe.texts, census.probe.faults)
	}
	// A function literal's parameter: the census follows no call of a literal, so it refuses the
	// parameter even where a store in it would give a string (typeTracer.probeLiteralParameter).
	switch {
	case census.literalProbeAt == "":
		t.Error("the server's source holds no function literal parameter to probe the census with")
	case census.literalProbeFollowed || len(census.literalProbe.texts) != 0:
		t.Errorf("the census follows the function literal parameter at %s through a planted store (%v): "+
			"it no longer refuses a literal's parameter", census.literalProbeAt, census.literalProbe.texts)
	}
	// A parameter of a function the source also uses as a value: the census names the fault that it
	// does not follow that function's calls (typeTracer.probeParameterOfAValue).
	switch {
	case census.valueProbeAt == "":
		t.Error("the server's source uses no declared function with a parameter as a value to probe the census with")
	case !slices.ContainsFunc(census.valueProbe.faults, func(fault string) bool {
		return strings.Contains(fault, "which the source also uses as a value")
	}):
		t.Errorf("following a parameter of the function at %s finds the faults %v, want the fault that "+
			"the function is also used as a value", census.valueProbeAt, census.valueProbe.faults)
	}
}

// eventTypeCensus is what the census finds: each type the server can set, with each place that
// sets it and where its string comes from, and each value it cannot follow; and what each probe of
// a branch that refuses a value found (typeTracer.probeUnfollowable, probeLiteralParameter and
// probeParameterOfAValue).
type eventTypeCensus struct {
	types                map[string][]string
	faults               []string
	probeAt              string
	probe                traced
	literalProbeAt       string
	literalProbeFollowed bool
	literalProbe         traced
	valueProbeAt         string
	valueProbe           traced
}

// sharedEventTypeCensus is the census both tests read, taken once per test binary from the
// copy-lock guard's graph.
var sharedEventTypeCensus = sync.OnceValues(func() (eventTypeCensus, error) {
	graph, err := sharedCopyLockGraph()
	if err != nil {
		return eventTypeCensus{}, err
	}
	return censusEventTypes(graph)
})

func writtenEventTypes(t *testing.T) eventTypeCensus {
	t.Helper()
	census, err := sharedEventTypeCensus()
	if err != nil {
		t.Fatal(err)
	}
	return census
}

// censusEventTypes follows every value the graph's source sets model.Event's Type from.
func censusEventTypes(graph *lockGraph) (eventTypeCensus, error) {
	field, err := eventTypeField(graph.info)
	if err != nil {
		return eventTypeCensus{}, err
	}
	tracer := newTypeTracer(graph)
	sites := tracer.writes[field]
	if len(sites) == 0 {
		return eventTypeCensus{}, errors.New("no place in the server's source sets model.Event's Type: the census reads nothing")
	}
	census := eventTypeCensus{types: map[string][]string{}}
	for _, site := range sites {
		at := graph.line(site.source, site.expr)
		var found traced
		tracer.follow(site, &found)
		for _, fault := range found.faults {
			census.faults = append(census.faults, "the type set at "+at+": "+fault)
		}
		for text, origins := range found.texts {
			if text == "" {
				continue
			}
			for _, from := range origins {
				census.types[text] = append(census.types[text], "set at "+at+" from "+from)
			}
		}
	}
	for text, places := range census.types {
		slices.Sort(places)
		census.types[text] = slices.Compact(places)
	}
	slices.Sort(census.faults)
	census.faults = slices.Compact(census.faults)
	census.probeAt, census.probe = tracer.probeUnfollowable()
	census.valueProbeAt, census.valueProbe = tracer.probeParameterOfAValue()
	// Last: the literal probe plants a store in the parameter it follows.
	census.literalProbeAt, census.literalProbeFollowed, census.literalProbe = tracer.probeLiteralParameter()
	return census, nil
}

// probeUnfollowable follows the first call of fmt.Sprintf in the source, a call of a function of
// another module, which the census cannot follow, and answers where it is and what it found.
func (tr *typeTracer) probeUnfollowable() (string, traced) {
	for _, source := range tr.graph.sources {
		var probe *ast.CallExpr
		ast.Inspect(source.file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || probe != nil {
				return probe == nil
			}
			if fn, _, _ := tr.callee(call.Fun); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && fn.Name() == "Sprintf" {
				probe = call
			}
			return probe == nil
		})
		if probe != nil {
			var found traced
			tr.follow(located{expr: probe, source: source}, &found)
			return tr.graph.line(source, probe), found
		}
	}
	return "", traced{}
}

// probeLiteralParameter plants a stored string in the first parameter of a function literal in the
// source and follows that parameter: the census follows no call of a literal, so it must answer
// that it cannot follow the parameter, and must not read the planted string.
func (tr *typeTracer) probeLiteralParameter() (string, bool, traced) {
	for _, source := range tr.graph.sources {
		var param *types.Var
		var name *ast.Ident
		ast.Inspect(source.file, func(node ast.Node) bool {
			literal, ok := node.(*ast.FuncLit)
			if !ok || param != nil {
				return param == nil
			}
			for _, field := range literal.Type.Params.List {
				for _, each := range field.Names {
					if v, ok := tr.graph.info.Defs[each].(*types.Var); ok && param == nil {
						param, name = v, each
					}
				}
			}
			return param == nil
		})
		if param == nil {
			continue
		}
		at := tr.graph.line(source, name)
		tr.writes[param] = append(tr.writes[param], located{
			expr:   &ast.BasicLit{ValuePos: name.Pos(), Kind: token.STRING, Value: `"planted.literal_parameter"`},
			source: source,
		})
		var found traced
		followed := tr.followObject(param, at, &found)
		return at, followed, found
	}
	return "", false, traced{}
}

// probeParameterOfAValue follows the first parameter of the first declared function the source
// also uses as a value: the census must name the fault that it does not follow that function's
// calls.
func (tr *typeTracer) probeParameterOfAValue() (string, traced) {
	for _, source := range tr.graph.sources {
		for _, declared := range source.file.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok || decl.Body == nil {
				continue
			}
			fn, ok := tr.graph.info.Defs[decl.Name].(*types.Func)
			if !ok || !tr.asValues[fn] || fn.Signature().Params().Len() == 0 {
				continue
			}
			at := tr.graph.line(source, decl.Name)
			var found traced
			tr.followObject(fn.Signature().Params().At(0), at, &found)
			return at, found
		}
	}
	return "", traced{}
}

// eventTypeField is model.Event's Type, as the graph's type information holds it.
func eventTypeField(info *types.Info) (*types.Var, error) {
	for _, object := range info.Defs {
		named, ok := object.(*types.TypeName)
		if !ok || named.Name() != "Event" || named.Pkg() == nil || named.Pkg().Path() != eventModelPackage ||
			named.Parent() != named.Pkg().Scope() {
			continue
		}
		structure, ok := named.Type().Underlying().(*types.Struct)
		if !ok {
			return nil, errors.New("model.Event is no struct: point the census at the event's type")
		}
		for index := range structure.NumFields() {
			if field := structure.Field(index); field.Name() == "Type" {
				return field, nil
			}
		}
		return nil, errors.New("model.Event has no field Type: point the census at the event's type")
	}
	return nil, errors.New("the graph type-checks no model.Event: point the census at the event's type")
}

// valueKind is how a stored value holds what it stores.
type valueKind uint8

const (
	// plainValue is the value of its expression.
	plainValue valueKind = iota
	// elementValue is an element of its expression, which a range statement ranges over.
	elementValue
	// unfollowedValue is one of the several values of its expression, or a key a range statement
	// ranges over, which the census does not follow.
	unfollowedValue
)

// located is one value of the source, in the file that holds it.
type located struct {
	expr   ast.Expr
	source moduleSource
	kind   valueKind
}

// paramPlace is a parameter of a declared function: which function, and its position.
type paramPlace struct {
	fn       *types.Func
	index    int
	variadic bool
}

// placedCall is one call of a declared function or method; shift is 1 for a method expression
// (T.method(receiver, ...)), whose first argument is the receiver.
type placedCall struct {
	call   *ast.CallExpr
	source moduleSource
	callee *types.Func
	shift  int
}

// traced is what following a value found: each string it can hold, with where that comes from,
// and each value on the way it cannot follow.
type traced struct {
	texts  map[string][]string
	faults []string
}

func (t *traced) add(text, from string) {
	if t.texts == nil {
		t.texts = map[string][]string{}
	}
	t.texts[text] = append(t.texts[text], from)
}

func (t *traced) fault(at, what string) {
	t.faults = append(t.faults, at+": "+what)
}

// typeTracer follows a value of the graph's source back to the strings it can hold (the shapes
// TestEveryEventTypeDispatchWritesIsAContractType names).
type typeTracer struct {
	graph *lockGraph
	// writes is every value the source stores in each variable and struct field.
	writes map[*types.Var][]located
	// params places each parameter of a declared function or method.
	params map[*types.Var]paramPlace
	// calls is every call of each declared function or method; interfaceCalls is every call of an
	// interface method, by the method's name, which reaches each method that implements it.
	calls          map[*types.Func][]placedCall
	interfaceCalls map[string][]placedCall
	// results is each value a declared function of one result returns.
	results map[*types.Func][]located
	// asValues are the functions the source uses other than by calling them.
	asValues map[*types.Func]bool
	// literalParams are the parameters of every function literal, whose calls the census does not
	// follow: a value that reaches one is a fault, even where the literal's body also stores in it.
	literalParams map[*types.Var]bool
	// following are the variables and functions being followed, which a cycle reaches again.
	following map[types.Object]bool
}

func newTypeTracer(graph *lockGraph) *typeTracer {
	tracer := &typeTracer{
		graph:          graph,
		writes:         map[*types.Var][]located{},
		params:         map[*types.Var]paramPlace{},
		calls:          map[*types.Func][]placedCall{},
		interfaceCalls: map[string][]placedCall{},
		results:        map[*types.Func][]located{},
		asValues:       map[*types.Func]bool{},
		literalParams:  map[*types.Var]bool{},
		following:      map[types.Object]bool{},
	}
	for fn := range graph.declared {
		params := fn.Signature().Params()
		for index := range params.Len() {
			tracer.params[params.At(index)] = paramPlace{
				fn: fn, index: index, variadic: fn.Signature().Variadic() && index == params.Len()-1,
			}
		}
	}
	for _, source := range graph.sources {
		tracer.index(source)
	}
	return tracer
}

// index records what source stores, calls, returns and uses as a value.
func (tr *typeTracer) index(source moduleSource) {
	info := tr.graph.info
	for _, declared := range source.file.Decls {
		decl, ok := declared.(*ast.FuncDecl)
		if !ok || decl.Body == nil {
			continue
		}
		fn, ok := info.Defs[decl.Name].(*types.Func)
		if !ok || fn.Signature().Results().Len() != 1 {
			continue
		}
		ast.Inspect(decl.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				if len(n.Results) == 1 {
					tr.results[fn] = append(tr.results[fn], located{expr: n.Results[0], source: source})
				}
			}
			return true
		})
	}
	called := map[*ast.Ident]bool{}
	ast.Inspect(source.file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			// A compound assignment (s += x) stores a value built from the one before, which the
			// census does not follow, and so does one of several results (a, b := f()).
			plain := len(n.Lhs) == len(n.Rhs) && (n.Tok == token.ASSIGN || n.Tok == token.DEFINE)
			for index, target := range n.Lhs {
				if plain {
					tr.store(target, located{expr: n.Rhs[index], source: source})
				} else {
					tr.store(target, located{expr: n.Rhs[min(index, len(n.Rhs)-1)], source: source, kind: unfollowedValue})
				}
			}
		case *ast.ValueSpec:
			for index, name := range n.Names {
				switch {
				case len(n.Values) == len(n.Names):
					tr.store(name, located{expr: n.Values[index], source: source})
				case len(n.Values) > 0:
					tr.store(name, located{expr: n.Values[0], source: source, kind: unfollowedValue})
				}
			}
		case *ast.RangeStmt:
			if n.Key != nil {
				tr.store(n.Key, located{expr: n.X, source: source, kind: unfollowedValue})
			}
			if n.Value != nil {
				tr.store(n.Value, located{expr: n.X, source: source, kind: elementValue})
			}
		case *ast.FuncLit:
			for _, field := range n.Type.Params.List {
				for _, name := range field.Names {
					if param, ok := info.Defs[name].(*types.Var); ok {
						tr.literalParams[param] = true
					}
				}
			}
		case *ast.CompositeLit:
			tr.indexLiteral(n, source)
		case *ast.CallExpr:
			callee, shift, name := tr.callee(n.Fun)
			if name != nil {
				called[name] = true
			}
			if callee == nil {
				break
			}
			call := placedCall{call: n, source: source, callee: callee, shift: shift}
			if receiver := callee.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
				tr.interfaceCalls[callee.Name()] = append(tr.interfaceCalls[callee.Name()], call)
			} else {
				tr.calls[callee] = append(tr.calls[callee], call)
			}
		}
		return true
	})
	ast.Inspect(source.file, func(node ast.Node) bool {
		if name, ok := node.(*ast.Ident); ok && !called[name] {
			if fn, ok := info.Uses[name].(*types.Func); ok {
				tr.asValues[fn.Origin()] = true
			}
		}
		return true
	})
}

// store records value as written into the variable or field target names, if it names one.
func (tr *typeTracer) store(target ast.Expr, value located) {
	info := tr.graph.info
	var object types.Object
	switch e := ast.Unparen(target).(type) {
	case *ast.Ident:
		if object = info.Defs[e]; object == nil {
			object = info.Uses[e]
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[e]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[e.Sel]
		}
	}
	if variable, ok := object.(*types.Var); ok {
		variable = variable.Origin()
		tr.writes[variable] = append(tr.writes[variable], value)
	}
}

// indexLiteral records each field a struct literal writes: by its key, or, where the literal names
// its type, by its position.
func (tr *typeTracer) indexLiteral(literal *ast.CompositeLit, source moduleSource) {
	info := tr.graph.info
	structure := tr.literalStruct(literal)
	for index, element := range literal.Elts {
		if pair, keyed := element.(*ast.KeyValueExpr); keyed {
			key, ok := pair.Key.(*ast.Ident)
			if !ok {
				continue
			}
			if field, ok := info.Uses[key].(*types.Var); ok && field.IsField() {
				field = field.Origin()
				tr.writes[field] = append(tr.writes[field], located{expr: pair.Value, source: source})
			}
			continue
		}
		if structure != nil && index < structure.NumFields() {
			field := structure.Field(index).Origin()
			tr.writes[field] = append(tr.writes[field], located{expr: element, source: source})
		}
	}
}

// literalStruct is the struct a literal that names its type builds, and nil for any other
// literal.
func (tr *typeTracer) literalStruct(literal *ast.CompositeLit) *types.Struct {
	var name *ast.Ident
	switch typ := ast.Unparen(literal.Type).(type) {
	case *ast.Ident:
		name = typ
	case *ast.SelectorExpr:
		name = typ.Sel
	}
	if name == nil {
		return nil
	}
	typeName, ok := tr.graph.info.Uses[name].(*types.TypeName)
	if !ok {
		return nil
	}
	structure, _ := typeName.Type().Underlying().(*types.Struct)
	return structure
}

// callee is the declared function or method a call names, the shift of its arguments, and the
// identifier that names it.
func (tr *typeTracer) callee(fun ast.Expr) (*types.Func, int, *ast.Ident) {
	info := tr.graph.info
	fun = ast.Unparen(fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	var fn *types.Func
	switch f := fun.(type) {
	case *ast.Ident:
		fn, _ = info.Uses[f].(*types.Func)
		if fn == nil {
			return nil, 0, f
		}
		return fn.Origin(), 0, f
	case *ast.SelectorExpr:
		shift := 0
		if selection, ok := info.Selections[f]; ok {
			fn, _ = selection.Obj().(*types.Func)
			if selection.Kind() == types.MethodExpr {
				shift = 1
			}
		} else {
			fn, _ = info.Uses[f.Sel].(*types.Func)
		}
		if fn == nil {
			return nil, 0, f.Sel
		}
		return fn.Origin(), shift, f.Sel
	}
	return nil, 0, nil
}

// follow adds what value can hold to into, or the fault that it cannot be followed.
func (tr *typeTracer) follow(value located, into *traced) {
	at := tr.graph.line(value.source, value.expr)
	switch value.kind {
	case unfollowedValue:
		into.fault(at, "one of several values of "+types.ExprString(value.expr))
		return
	case elementValue:
		tr.followElements(value.expr, value.source, into)
		return
	}
	info := tr.graph.info
	switch expr := ast.Unparen(value.expr).(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			if text, err := strconv.Unquote(expr.Value); err == nil {
				into.add(text, at)
				return
			}
		}
	case *ast.Ident:
		if tr.followObject(info.Uses[expr], at, into) {
			return
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[expr]; ok {
			if selection.Kind() == types.FieldVal && tr.followObject(selection.Obj(), at, into) {
				return
			}
		} else if tr.followObject(info.Uses[expr.Sel], at, into) {
			return
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			var head, tail traced
			tr.follow(located{expr: expr.X, source: value.source}, &head)
			tr.follow(located{expr: expr.Y, source: value.source}, &tail)
			into.faults = append(into.faults, head.faults...)
			into.faults = append(into.faults, tail.faults...)
			for left := range head.texts {
				for right := range tail.texts {
					into.add(left+right, at)
				}
			}
			return
		}
	case *ast.CallExpr:
		if tr.followCall(expr, value.source, into) {
			return
		}
	}
	into.fault(at, types.ExprString(value.expr))
}

// followObject follows a constant, or a variable or field through every value stored in it and,
// for a parameter, every argument passed to it. It answers false for an object it cannot follow.
func (tr *typeTracer) followObject(object types.Object, at string, into *traced) bool {
	switch named := object.(type) {
	case *types.Const:
		if named.Val().Kind() != constant.String {
			return false
		}
		into.add(constant.StringVal(named.Val()), at)
		return true
	case *types.Var:
		variable := named.Origin()
		if tr.literalParams[variable] {
			return false
		}
		place, isParam := tr.params[variable]
		stored := tr.writes[variable]
		if !isParam && len(stored) == 0 {
			return false
		}
		if tr.following[variable] {
			return true
		}
		tr.following[variable] = true
		defer delete(tr.following, variable)
		if isParam {
			tr.followArguments(place, at, into)
		}
		for _, value := range stored {
			tr.follow(value, into)
		}
		return true
	}
	return false
}

// followArguments follows the argument each call passes to a parameter: a call of its function,
// and, for a method, a call of each interface method the copy-lock graph resolves to it.
func (tr *typeTracer) followArguments(place paramPlace, at string, into *traced) {
	fn := place.fn
	if tr.asValues[fn] {
		into.fault(at, "a parameter of "+functionName(fn)+", which the source also uses as a value, whose calls are not followed")
	}
	calls := slices.Clone(tr.calls[fn])
	// A call of an interface method reaches fn where the graph resolves that method to fn's body
	// (lockGraph.funcTargets), a method an implementing type promotes from an embedded one included.
	if fn.Signature().Recv() != nil {
		body := tr.graph.declared[fn]
		for _, call := range tr.interfaceCalls[fn.Name()] {
			if slices.Contains(tr.graph.funcTargets(call.callee), body) {
				calls = append(calls, call)
			}
		}
	}
	// No call reaching the parameter is no value: a function only another module calls holds
	// arguments the census cannot see.
	if len(calls) == 0 && !tr.asValues[fn] {
		into.fault(at, "a parameter of "+functionName(fn)+", which no call in the server's source reaches")
	}
	for _, call := range calls {
		index := place.index + call.shift
		where := tr.graph.line(call.source, call.call)
		switch {
		case place.variadic && call.call.Ellipsis.IsValid():
			into.fault(where, fmt.Sprintf("a call that passes a slice to %s's variadic parameter", functionName(fn)))
		case place.variadic:
			for _, argument := range call.call.Args[min(index, len(call.call.Args)):] {
				tr.follow(located{expr: argument, source: call.source}, into)
			}
		case index < len(call.call.Args):
			tr.follow(located{expr: call.call.Args[index], source: call.source}, into)
		default:
			into.fault(where, fmt.Sprintf("a call that passes another call's several results to %s", functionName(fn)))
		}
	}
}

// followCall follows a conversion through its operand, and a call of a declared function of one
// result through each value it returns. It answers false for a call it cannot follow.
func (tr *typeTracer) followCall(call *ast.CallExpr, source moduleSource, into *traced) bool {
	var name *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		name = f
	case *ast.SelectorExpr:
		name = f.Sel
	}
	if name != nil && len(call.Args) == 1 {
		if _, conversion := tr.graph.info.Uses[name].(*types.TypeName); conversion {
			tr.follow(located{expr: call.Args[0], source: source}, into)
			return true
		}
	}
	fn, shift, _ := tr.callee(call.Fun)
	if fn == nil || shift != 0 || fn.Signature().Results().Len() != 1 {
		return false
	}
	if _, declared := tr.graph.declared[fn]; !declared {
		return false
	}
	if tr.following[fn] {
		return true
	}
	tr.following[fn] = true
	defer delete(tr.following, fn)
	for _, value := range tr.results[fn] {
		tr.follow(value, into)
	}
	if result := fn.Signature().Results().At(0); result.Name() != "" {
		for _, value := range tr.writes[result.Origin()] {
			tr.follow(value, into)
		}
	}
	return true
}

// followElements follows each element of what a range statement ranges over: a literal, or a
// variable that only literals are stored in.
func (tr *typeTracer) followElements(ranged ast.Expr, source moduleSource, into *traced) {
	switch expr := ast.Unparen(ranged).(type) {
	case *ast.CompositeLit:
		for _, element := range expr.Elts {
			if pair, keyed := element.(*ast.KeyValueExpr); keyed {
				element = pair.Value
			}
			tr.follow(located{expr: element, source: source}, into)
		}
		return
	case *ast.Ident:
		variable, ok := tr.graph.info.Uses[expr].(*types.Var)
		if !ok {
			break
		}
		variable = variable.Origin()
		stored := tr.writes[variable]
		if _, isParam := tr.params[variable]; isParam || tr.literalParams[variable] || len(stored) == 0 ||
			slices.ContainsFunc(stored, func(value located) bool { return value.kind != plainValue }) {
			break
		}
		if tr.following[variable] {
			return
		}
		tr.following[variable] = true
		defer delete(tr.following, variable)
		for _, value := range stored {
			tr.followElements(value.expr, value.source, into)
		}
		return
	}
	into.fault(tr.graph.line(source, ranged), "an element of "+types.ExprString(ranged))
}
