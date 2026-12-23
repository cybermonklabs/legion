package supervise

import (
	"go/ast"
	"go/constant"
	gotoken "go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

func (s *goSource) assignments() map[types.Object][]ast.Expr {
	if s.given != nil {
		return s.given
	}
	given := map[types.Object][]ast.Expr{}
	give := func(target, expr ast.Expr) {
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
			if object := s.info.ObjectOf(ident); object != nil {
				given[object] = append(given[object], expr)
			}
		}
	}
	decls := s.funcs()
	for _, file := range s.files {
		ast.Inspect(file, func(node ast.Node) bool {
			paired(node, give)
			switch node := node.(type) {
			case *ast.RangeStmt:
				if node.Value != nil {
					give(node.Value, node.X)
				}
				if typ := s.info.Types[node.X].Type; node.Key != nil && typ != nil {
					switch typ.Underlying().(type) {
					case *types.Map, *types.Chan, *types.Signature:
						give(node.Key, node.X)
					}
				}
			case *ast.CallExpr:
				fn := s.callee(node)
				decl, declared := decls[fn]
				if !declared {
					return true
				}
				for i, param := range s.params(decl) {
					if param != nil && i < len(node.Args) {
						given[param] = append(given[param], node.Args[i])
					}
				}
			}
			return true
		})
	}
	s.given = given
	return given
}

type fieldOf struct{ variable, field types.Object }

func (s *goSource) fieldAssignments() map[fieldOf][]ast.Expr {
	given := map[fieldOf][]ast.Expr{}
	local := func(ident *ast.Ident) types.Object {
		variable, ok := s.info.ObjectOf(ident).(*types.Var)
		if !ok || variable.Parent() == nil || variable.Parent() == s.pkg.Scope() {
			return nil
		}
		return variable
	}
	add := func(variable, field types.Object, expr ast.Expr) {
		given[fieldOf{variable, field}] = append(given[fieldOf{variable, field}], expr)
	}
	literal := func(variable types.Object, expr ast.Expr) {
		expr = ast.Unparen(expr)
		if address, ok := expr.(*ast.UnaryExpr); ok && address.Op == gotoken.AND {
			expr = ast.Unparen(address.X)
		}
		lit, ok := expr.(*ast.CompositeLit)
		if !ok || s.info.Types[lit].Type == nil {
			return
		}
		fields, ok := s.info.Types[lit].Type.Underlying().(*types.Struct)
		if !ok {
			return
		}
		for i, elt := range lit.Elts {
			if pair, keyed := elt.(*ast.KeyValueExpr); keyed {
				if key, ok := pair.Key.(*ast.Ident); ok && s.info.Uses[key] != nil {
					add(variable, s.info.Uses[key], pair.Value)
				}
			} else if i < fields.NumFields() {
				add(variable, fields.Field(i), elt)
			}
		}
	}
	give := func(target, expr ast.Expr) {
		switch target := ast.Unparen(target).(type) {
		case *ast.Ident:
			if variable := local(target); variable != nil {
				literal(variable, expr)
			}
		case *ast.SelectorExpr:
			x, ok := ast.Unparen(target.X).(*ast.Ident)
			if selection := s.info.Selections[target]; ok && selection != nil && selection.Kind() == types.FieldVal {
				if variable := local(x); variable != nil {
					add(variable, selection.Obj(), expr)
				}
			}
		}
	}
	for _, file := range s.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				paired(node, give)
				return true
			})
		}
	}
	return given
}

func paired(node ast.Node, give func(target, expr ast.Expr)) {
	var lhs, rhs []ast.Expr
	switch node := node.(type) {
	case *ast.AssignStmt:
		lhs, rhs = node.Lhs, node.Rhs
	case *ast.ValueSpec:
		lhs = make([]ast.Expr, len(node.Names))
		for i, name := range node.Names {
			lhs[i] = name
		}
		rhs = node.Values
	}
	for i, left := range lhs {
		if len(lhs) == len(rhs) {
			give(left, rhs[i])
		} else if len(rhs) == 1 {
			give(left, rhs[0])
		}
	}
}

type refusalTaint struct {
	src           *goSource
	fields        func(field *types.Var) bool
	methods       []string
	answered      map[types.Object]bool
	tainted       map[types.Object]bool
	taintedFields map[fieldOf]bool
}

func (s *goSource) refusalWords(t *testing.T) *refusalTaint {
	t.Helper()
	taint := &refusalTaint{src: s, answered: map[types.Object]bool{}, tainted: map[types.Object]bool{}, taintedFields: map[fieldOf]bool{}}
	if s.pkg.Path() == supervisePath {
		fields := map[types.Object]bool{}
		for _, field := range []struct{ typ, field string }{
			{"StreamLateRefusal", "Error"}, {"StreamPromptResult", "Error"}, {"PromptRefused", "Err"}, {"Delivery", "LastSendError"},
			{"TurnOutcome", "Message"}, {"RequestTurnOutcome", "Message"},
		} {
			named, _ := s.pkg.Scope().Lookup(field.typ).(*types.TypeName)
			if named == nil {
				t.Fatalf("the package declares no type %s, whose %s this test reads as a refusal's words", field.typ, field.field)
			}
			object, _, _ := types.LookupFieldOrMethod(named.Type(), false, s.pkg, field.field)
			if object == nil {
				t.Fatalf("%s has no field %s, which this test reads as a refusal's words", field.typ, field.field)
			}
			fields[object] = true
		}
		taint.fields = func(field *types.Var) bool { return fields[field] }
		taint.methods = []string{"RefusalReason", "LastRefusal"}
	} else {
		taint.fields = func(field *types.Var) bool {
			return stringKind(field.Type()) && slices.Contains([]string{"Error", "Reason", "Message"}, field.Name())
		}
		taint.methods = []string{"Reason", "RefusalReason"}
	}
	taint.spread()
	return taint
}

func (r *refusalTaint) spread() {
	given, fieldsGiven := r.src.assignments(), r.src.fieldAssignments()
	for changed := true; changed; {
		changed = false
		for target, exprs := range given {
			for _, expr := range exprs {
				if !r.tainted[target] && carriesText(target.Type()) && r.reaches(expr) {
					r.tainted[target], changed = true, true
				}
				if !r.answered[target] && r.sendAnswer(target, expr) {
					r.answered[target], changed = true, true
				}
			}
		}
		for target, exprs := range fieldsGiven {
			if r.taintedFields[target] || !carriesText(target.field.Type()) {
				continue
			}
			if slices.ContainsFunc(exprs, r.reaches) {
				r.taintedFields[target], changed = true, true
			}
		}
	}
}

func carriesText(typ types.Type) bool {
	if types.Identical(typ, errorType) || stringKind(typ) {
		return true
	}
	switch under := typ.Underlying().(type) {
	case *types.Slice:
		elem, ok := under.Elem().Underlying().(*types.Basic)
		return ok && (elem.Kind() == types.Byte || elem.Kind() == types.Rune) || carriesText(under.Elem())
	case *types.Array:
		return carriesText(under.Elem())
	case *types.Map:
		return carriesText(under.Key()) || carriesText(under.Elem())
	case *types.Pointer:
		return carriesText(under.Elem())
	}
	return false
}

var errorType = types.Universe.Lookup("error").Type()

func (r *refusalTaint) sendAnswer(target types.Object, expr ast.Expr) bool {
	if !types.Identical(target.Type(), errorType) {
		return false
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return r.answered[r.src.info.Uses[expr]]
	case *ast.CallExpr:
		return sends(r.src.callee(expr))
	}
	return false
}

func sends(fn *types.Func) bool {
	if fn == nil || fn.Signature().Recv() == nil {
		return false
	}
	receiver := fn.Signature().Recv().Type()
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	return isNamed(receiver, runtimePath, "Conn") || isNamed(receiver, streamPath, "Conn")
}

func (r *refusalTaint) reaches(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			if selection := r.src.info.Selections[node]; selection != nil && selection.Kind() == types.FieldVal {
				if field, ok := selection.Obj().(*types.Var); ok && r.fields(field) {
					found = true
				}
				if x, ok := ast.Unparen(node.X).(*ast.Ident); ok && r.taintedFields[fieldOf{r.src.info.Uses[x], selection.Obj()}] {
					found = true
				}
			}
		case *ast.Ident:
			if r.tainted[r.src.info.Uses[node]] {
				found = true
			}
		case *ast.CallExpr:
			fn := r.src.callee(node)
			if fn != nil && slices.Contains(r.methods, fn.Name()) {
				found = true
			}
			if selector, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok && fn != nil && fn.Name() == "Error" {
				if answer, ok := ast.Unparen(selector.X).(*ast.Ident); ok && r.answered[r.src.info.Uses[answer]] {
					found = true
				}
			}
			if !found && r.src.mints(node) {
				return false
			}
		}
		return !found
	})
	return found
}

func (s *goSource) mints(call *ast.CallExpr) bool {
	if fun := s.info.Types[call.Fun]; fun.IsType() || fun.IsBuiltin() {
		return false
	}
	typ := s.info.Types[call].Type
	_, named := types.Unalias(typ).(*types.Named)
	return named && stringKind(typ)
}

func stringKind(typ types.Type) bool {
	basic, ok := typ.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

type wordMatch struct {
	at       ast.Node
	in, what string
}

func (s *goSource) refusalMatches(t *testing.T) []wordMatch {
	t.Helper()
	taint := s.refusalWords(t)
	var found []wordMatch
	for _, file := range s.files {
		for _, decl := range file.Decls {
			for _, match := range taint.matches(decl) {
				match.in = s.declName(decl)
				found = append(found, match)
			}
		}
	}
	return found
}

var textMatchers = []string{
	"Compare", "Contains", "ContainsAny", "ContainsFunc", "ContainsRune", "Count", "Cut", "CutPrefix",
	"CutSuffix", "Equal", "EqualFold", "Fields", "FieldsFunc", "FieldsFuncSeq", "FieldsSeq", "HasPrefix",
	"HasSuffix", "Index", "IndexAny", "IndexByte", "IndexFunc", "IndexRune", "LastIndex", "LastIndexAny",
	"LastIndexByte", "LastIndexFunc", "Lines", "Split", "SplitAfter", "SplitAfterN", "SplitAfterSeq",
	"SplitN", "SplitSeq",
}

var elementMatchers = map[string][]string{
	"slices": {"BinarySearch", "BinarySearchFunc", "Compare", "CompareFunc", "Contains", "ContainsFunc", "Equal", "EqualFunc", "Index", "IndexFunc"},
	"maps":   {"Equal", "EqualFunc"},
	"cmp":    {"Compare", "Less"},
	"sort":   {"SearchStrings"},
}

func textMatcher(fn *types.Func) bool {
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	method := fn.Signature().Recv() != nil
	switch fn.Pkg().Path() {
	case "strings", "bytes":
		return !method && slices.Contains(textMatchers, fn.Name())
	case "regexp":
		return strings.HasPrefix(fn.Name(), "Match") || method && (strings.HasPrefix(fn.Name(), "Find") || fn.Name() == "Split")
	case "path", "path/filepath":
		return !method && fn.Name() == "Match"
	case "fmt":
		return !method && strings.HasPrefix(fn.Name(), "Sscan")
	}
	return false
}

func elementMatcher(fn *types.Func) bool {
	return fn != nil && fn.Pkg() != nil && fn.Signature().Recv() == nil && slices.Contains(elementMatchers[fn.Pkg().Path()], fn.Name())
}

func holdsText(typ types.Type) bool {
	if stringKind(typ) {
		return true
	}
	switch under := typ.Underlying().(type) {
	case *types.Slice:
		return holdsText(under.Elem())
	case *types.Array:
		return holdsText(under.Elem())
	case *types.Map:
		return holdsText(under.Key()) || holdsText(under.Elem())
	}
	return false
}

func (r *refusalTaint) matches(node ast.Node) []wordMatch {
	text := func(expr ast.Expr) bool {
		typ := r.src.info.Types[expr].Type
		return typ != nil && stringKind(typ) && r.reaches(expr)
	}
	texts := func(expr ast.Expr) bool {
		typ := r.src.info.Types[expr].Type
		return typ != nil && holdsText(typ) && r.reaches(expr)
	}
	empty := func(expr ast.Expr) bool {
		tv := r.src.info.Types[expr]
		return tv.IsNil() || tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == ""
	}
	compares := func(a, b ast.Expr) bool { return text(a) && !empty(b) || text(b) && !empty(a) }
	var found []wordMatch
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			fn := r.src.callee(node)
			reached := r.reaches
			switch {
			case textMatcher(fn):
			case elementMatcher(fn):
				reached = texts
			default:
				return true
			}
			operands := slices.Clone(node.Args)
			if selector, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok && r.src.info.Selections[selector] != nil {
				operands = append(operands, selector.X)
			}
			if slices.ContainsFunc(operands, reached) {
				found = append(found, wordMatch{at: node, what: "a call of " + fn.FullName()})
			}
		case *ast.IndexExpr:
			if typ := r.src.info.Types[node.X].Type; typ != nil {
				if _, isMap := typ.Underlying().(*types.Map); isMap && text(node.Index) {
					found = append(found, wordMatch{at: node, what: "a map lookup keyed by a text"})
				}
			}
		case *ast.BinaryExpr:
			switch node.Op {
			case gotoken.EQL, gotoken.NEQ, gotoken.LSS, gotoken.LEQ, gotoken.GTR, gotoken.GEQ:
				if compares(node.X, node.Y) {
					found = append(found, wordMatch{at: node, what: "a comparison with " + node.Op.String()})
				}
			}
		case *ast.SwitchStmt:
			if node.Tag == nil {
				return true
			}
			tagText, tagEmpty := text(node.Tag), empty(node.Tag)
			for _, stmt := range node.Body.List {
				if slices.ContainsFunc(stmt.(*ast.CaseClause).List, func(c ast.Expr) bool { return tagText && !empty(c) || text(c) && !tagEmpty }) {
					found = append(found, wordMatch{at: node, what: "a switch"})
					break
				}
			}
		}
		return true
	})
	return found
}
