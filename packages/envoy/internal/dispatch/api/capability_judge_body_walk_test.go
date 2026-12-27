package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type judgeBodySourceSet struct {
	files   *token.FileSet
	funcs   map[string]*ast.FuncDecl
	imports map[*ast.FuncDecl]map[string]bool
	fields  map[string]map[string]bool
}

func embeddedJudgeSources(t *testing.T) map[string][]byte {
	t.Helper()
	names, err := fs.Glob(judgeBodySources, "*.go")
	if err != nil || len(names) == 0 {
		t.Fatalf("read the judges' files: %v, %d files", err, len(names))
	}
	files := map[string][]byte{}
	for _, name := range names {
		source, err := judgeBodySources.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		files[name] = source
	}
	return files
}

func judgeBodySourcesOf(t *testing.T, files map[string][]byte) judgeBodySourceSet {
	t.Helper()
	sources := judgeBodySourceSet{files: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, imports: map[*ast.FuncDecl]map[string]bool{},
		fields: map[string]map[string]bool{}}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file, err := parser.ParseFile(sources.files, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		imports := importNamesOf(file)
		for _, declared := range file.Decls {
			switch declared := declared.(type) {
			case *ast.FuncDecl:
				if declared.Body != nil {
					sources.funcs[declaredFuncKey(declared)] = declared
					sources.imports[declared] = imports
				}
			case *ast.GenDecl:
				for _, spec := range declared.Specs {
					if typ, ok := spec.(*ast.TypeSpec); ok {
						if fields, ok := typ.Type.(*ast.StructType); ok {
							sources.fields[typ.Name.Name] = fieldNamesOf(fields)
						}
					}
				}
			}
		}
	}
	return sources
}

func importNamesOf(file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, imported := range file.Imports {
		if imported.Name != nil {
			names[imported.Name.Name] = true
			continue
		}
		path := strings.Split(strings.Trim(imported.Path.Value, `"`), "/")
		name := path[len(path)-1]
		if len(path) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = path[len(path)-2]
		}
		names[name] = true
	}
	return names
}

func declaredFuncKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return typeNameOf(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func typeNameOf(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.StarExpr:
		return typeNameOf(typed.X)
	case *ast.Ident:
		return typed.Name
	case *ast.IndexExpr:
		return typeNameOf(typed.X)
	}
	return ""
}

func judgeFuncKey(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	name = strings.TrimSuffix(name[strings.LastIndex(name, "/")+1:], "-fm")
	_, name, _ = strings.Cut(name, ".")
	receiver, method, isMethod := strings.Cut(name, ".")
	if !isMethod {
		return name
	}
	return strings.Trim(receiver, "(*)") + "." + method
}

var apiPackagePath = reflect.TypeOf(ruleStep{}).PkgPath()

func sourceTypeName(typ reflect.Type) string {
	if typ.Kind() == reflect.Pointer {
		return "*" + sourceTypeName(typ.Elem())
	}
	if typ.PkgPath() == apiPackagePath {
		return typ.Name()
	}
	return typ.String()
}

type judgedBodyShape struct {
	name     string
	declared []string
	union    bool
	judge    string
}

func (each judgedBodyRoute) shape() judgedBodyShape {
	shape := judgedBodyShape{name: each.name, union: len(each.route.Body.Arms) > 0, judge: judgeFuncKey(each.judged.judge)}
	for _, body := range decodableBodies(each.route.Body) {
		if name := sourceTypeName(reflect.TypeOf(body)); !slices.Contains(shape.declared, name) {
			shape.declared = append(shape.declared, name)
		}
	}
	return shape
}

type judgedBodyRead struct {
	typ    string
	tested bool
	site   string
}

func judgedBodyFaults(sources judgeBodySourceSet, shapes []judgedBodyShape) []string {
	var faults []string
	reads := map[string][]judgedBodyRead{}
	declaredAt := map[string]map[string]bool{}
	for _, shape := range shapes {
		walk := &judgedBodyWalk{sources: sources, seen: map[string]bool{}}
		if fn := sources.funcs[shape.judge]; fn != nil {
			walk.function(shape.judge, stepHoldersOf(fn))
		} else {
			faults = append(faults, shape.name+": its judge "+shape.judge+" is in none of the files the test reads (judgeBodySources)")
		}
		for _, fault := range walk.faults {
			faults = append(faults, shape.name+": "+fault)
		}
		reads[shape.name] = walk.reads
		for _, read := range walk.reads {
			if declaredAt[read.site] == nil {
				declaredAt[read.site] = map[string]bool{}
			}
			for _, declared := range shape.declared {
				declaredAt[read.site][declared] = true
			}
		}
	}
	for _, shape := range shapes {
		read := map[string]bool{}
		for _, got := range reads[shape.name] {
			read[got.typ] = true
			switch {
			case len(shape.declared) == 0:
				faults = append(faults, fmt.Sprintf("%s declares no body, and its judge reads one as %s at %s", shape.name, got.typ, got.site))
			case slices.Contains(shape.declared, got.typ):
			case got.tested && declaredAt[got.site][got.typ]:
			case got.tested:
				faults = append(faults, fmt.Sprintf("%s: its judge tests its body for %s at %s, which no route that reaches that read declares; the route declares %v",
					shape.name, got.typ, got.site, shape.declared))
			default:
				faults = append(faults, fmt.Sprintf("%s: its judge reads its body as %s at %s, and the route declares %v", shape.name, got.typ, got.site, shape.declared))
			}
		}
		if len(reads[shape.name]) == 0 {
			if shape.union {
				faults = append(faults, fmt.Sprintf("%s decodes a union of %v, and its judge reads none of them", shape.name, shape.declared))
			}
			continue
		}
		for _, body := range shape.declared {
			if !read[body] {
				faults = append(faults, fmt.Sprintf("%s decodes %s, and its judge reads its body as no such value", shape.name, body))
			}
		}
	}
	return faults
}

type judgedBodyHolders struct {
	steps, decoded, bodies map[string]bool
	scoped                 []judgedBodyScope
}

type judgedBodyScope struct {
	name     string
	from, to token.Pos
}

func newJudgedBodyHolders() judgedBodyHolders {
	return judgedBodyHolders{steps: map[string]bool{}, decoded: map[string]bool{}, bodies: map[string]bool{}}
}

func stepHoldersOf(fn *ast.FuncDecl) judgedBodyHolders {
	holders := newJudgedBodyHolders()
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			switch typeNameOf(field.Type) {
			case "ruleStep":
				holders.steps[name.Name] = true
			case "v2Request":
				holders.decoded[name.Name] = true
			}
		}
	}
	return holders
}

func (h judgedBodyHolders) clone() judgedBodyHolders {
	return judgedBodyHolders{steps: maps.Clone(h.steps), decoded: maps.Clone(h.decoded), bodies: maps.Clone(h.bodies), scoped: slices.Clone(h.scoped)}
}

func (h judgedBodyHolders) signature() string {
	var parts []string
	for kind, names := range map[string]map[string]bool{"step": h.steps, "decoded": h.decoded, "body": h.bodies} {
		for name := range names {
			parts = append(parts, kind+":"+name)
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (h judgedBodyHolders) empty() bool {
	return len(h.steps) == 0 && len(h.decoded) == 0 && len(h.bodies) == 0
}

func (h judgedBodyHolders) isStep(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.steps[expr.Name]
	case *ast.UnaryExpr:
		return expr.Op == token.AND && h.isStep(expr.X)
	case *ast.StarExpr:
		return h.isStep(expr.X)
	}
	return false
}

func (h judgedBodyHolders) isDecoded(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return h.decoded[expr.Name]
	case *ast.SelectorExpr:
		return expr.Sel.Name == "decoded" && h.isStep(expr.X)
	}
	return false
}

func (h judgedBodyHolders) isBody(expr ast.Expr) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if h.bodies[expr.Name] {
			return true
		}
		return slices.ContainsFunc(h.scoped, func(scope judgedBodyScope) bool {
			return scope.name == expr.Name && scope.from <= expr.Pos() && expr.Pos() < scope.to
		})
	case *ast.SelectorExpr:
		return expr.Sel.Name == "body" && h.isDecoded(expr.X)
	}
	return false
}

func (h judgedBodyHolders) holds(node ast.Node) bool {
	expr, ok := node.(ast.Expr)
	return ok && (h.isStep(expr) || h.isDecoded(expr) || h.isBody(expr))
}

func (h judgedBodyHolders) handFrom(from judgedBodyHolders, name string, value ast.Expr) {
	switch {
	case name == "" || name == "_":
	case from.isStep(value):
		h.steps[name] = true
	case from.isDecoded(value):
		h.decoded[name] = true
	case from.isBody(value):
		h.bodies[name] = true
	}
}

type judgedBodyWalk struct {
	sources judgeBodySourceSet
	seen    map[string]bool
	reads   []judgedBodyRead
	faults  []string
}

func (w *judgedBodyWalk) function(key string, given judgedBodyHolders) {
	if w.seen[key+"|"+given.signature()] {
		return
	}
	w.seen[key+"|"+given.signature()] = true
	fn := w.sources.funcs[key]
	holders := given.clone()
	tested := map[*ast.TypeAssertExpr]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) == 2 && len(node.Rhs) == 1 {
				if assert, ok := ast.Unparen(node.Rhs[0]).(*ast.TypeAssertExpr); ok && assert.Type != nil && holders.isBody(assert.X) {
					tested[assert] = true
					w.read(assert.Type, true, assert)
				}
			}
			if len(node.Lhs) == len(node.Rhs) {
				for index, lhs := range node.Lhs {
					if name, ok := lhs.(*ast.Ident); ok {
						holders.handFrom(holders, name.Name, node.Rhs[index])
					}
				}
			}
		case *ast.ValueSpec:
			if len(node.Names) == len(node.Values) {
				for index, name := range node.Names {
					holders.handFrom(holders, name.Name, node.Values[index])
				}
			}
		case *ast.TypeSwitchStmt:
			assert := typeSwitchAssertOf(node)
			if assert == nil || !holders.isBody(assert.X) {
				return true
			}
			tested[assert] = true
			bound := typeSwitchBoundName(node)
			for _, clause := range node.Body.List {
				clause := clause.(*ast.CaseClause)
				for _, typ := range clause.List {
					if ident, ok := typ.(*ast.Ident); !ok || ident.Name != "nil" {
						w.read(typ, true, assert)
					}
				}
				if bound != "" && len(clause.List) != 1 {
					holders.scoped = append(holders.scoped, judgedBodyScope{name: bound, from: clause.Pos(), to: clause.End()})
				}
			}
		}
		return true
	})
	w.uses(key, fn, holders, judgedBodyLocalsOf(fn), tested)
}

func (w *judgedBodyWalk) uses(key string, fn *ast.FuncDecl, holders judgedBodyHolders, locals judgedBodyLocals, tested map[*ast.TypeAssertExpr]bool) {
	called := map[*ast.CallExpr]bool{}
	var parents []ast.Node
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		if assert, ok := node.(*ast.TypeAssertExpr); ok && assert.Type != nil && !tested[assert] && holders.isBody(assert.X) {
			w.read(assert.Type, false, assert)
		}
		if len(parents) > 0 && holders.holds(node) && !holders.holds(parents[len(parents)-1]) {
			if call := w.use(key, node.(ast.Expr), holders, parents); call != nil && !called[call] {
				called[call] = true
				w.call(key, call, holders, locals)
			}
		}
		parents = append(parents, node)
		return true
	})
}

func (w *judgedBodyWalk) use(key string, held ast.Expr, holders judgedBodyHolders, parents []ast.Node) *ast.CallExpr {
	switch parent := parents[len(parents)-1].(type) {
	case *ast.SelectorExpr:
		if parent.X != held {
			return nil
		}
		depth := 2
		for {
			if _, paren := parentAt(parents, depth).(*ast.ParenExpr); !paren {
				break
			}
			depth++
		}
		if call, ok := parentAt(parents, depth).(*ast.CallExpr); ok && ast.Unparen(call.Fun) == ast.Expr(parent) {
			return call
		}
		if w.sources.fields[heldTypeOf(held, holders)][parent.Sel.Name] {
			return nil
		}
		w.fault(fmt.Sprintf("%s: %s takes %s, a method value of the step or its body, which the walk cannot follow",
			w.sources.files.Position(parent.Pos()), key, types.ExprString(parent)))
		return nil
	case *ast.CallExpr:
		if parent.Fun != held {
			return parent
		}
	case *ast.KeyValueExpr:
		if parent.Key == held {
			return nil
		}
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, held) {
			return nil
		}
		if index := slices.Index(parent.Rhs, held); len(parent.Lhs) == len(parent.Rhs) {
			if _, local := parent.Lhs[index].(*ast.Ident); local {
				return nil
			}
		}
	case *ast.TypeAssertExpr, *ast.BinaryExpr, *ast.Field, *ast.ValueSpec, *ast.LabeledStmt, *ast.BranchStmt:
		return nil
	case *ast.RangeStmt:
		if parent.X != held {
			return nil
		}
	}
	w.fault(fmt.Sprintf("%s: the step or its body leaves the walk at %s (%s), which the walk cannot follow",
		key, w.sources.files.Position(held.Pos()), types.ExprString(held)))
	return nil
}

func parentAt(parents []ast.Node, depth int) ast.Node {
	if len(parents) < depth {
		return nil
	}
	return parents[len(parents)-depth]
}

func (w *judgedBodyWalk) call(caller string, call *ast.CallExpr, holders judgedBodyHolders, locals judgedBodyLocals) {
	fn := w.sources.funcs[caller]
	handed := fmt.Sprintf("%s: %s hands the step or its body to %s", w.sources.files.Position(call.Pos()), caller, types.ExprString(call.Fun))
	var key string
	var receiver ast.Expr
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		switch {
		case locals.of(fun) != nil:
			w.fault(handed + ", a local function value, which the walk cannot follow")
			return
		case types.Universe.Lookup(fun.Name) != nil:
			w.fault(handed + ", a builtin, which the walk cannot follow")
			return
		default:
			key = fun.Name
		}
	case *ast.SelectorExpr:
		switch {
		case holders.isStep(fun.X):
			key, receiver = "ruleStep."+fun.Sel.Name, fun.X
		case holders.isDecoded(fun.X):
			key, receiver = "v2Request."+fun.Sel.Name, fun.X
		case isReceiverIdent(fun.X, fn, locals):
			key = typeNameOf(fn.Recv.List[0].Type) + "." + fun.Sel.Name
		case isImportIdent(fun.X, w.sources.imports[fn], locals):
			w.fault(handed + ", in an imported package, which the walk cannot follow")
			return
		}
	}
	callee := w.sources.funcs[key]
	if key == "" || callee == nil {
		w.fault(handed + ", which is in none of the files the test reads (judgeBodySources)")
		return
	}
	given := newJudgedBodyHolders()
	params := paramNamesOf(callee)
	for index, arg := range call.Args {
		if len(params) == 0 {
			break
		}
		given.handFrom(holders, params[min(index, len(params)-1)], arg)
	}
	if receiver != nil && callee.Recv != nil && len(callee.Recv.List) > 0 && len(callee.Recv.List[0].Names) > 0 {
		given.handFrom(holders, callee.Recv.List[0].Names[0].Name, receiver)
	}
	if !given.empty() {
		w.function(key, given)
	}
}

func (w *judgedBodyWalk) read(typ ast.Expr, tested bool, at ast.Node) {
	w.reads = append(w.reads, judgedBodyRead{typ: types.ExprString(typ), tested: tested, site: w.sources.files.Position(at.Pos()).String()})
}

func (w *judgedBodyWalk) fault(message string) {
	w.faults = append(w.faults, message)
}

func heldTypeOf(held ast.Expr, holders judgedBodyHolders) string {
	switch {
	case holders.isStep(held):
		return "ruleStep"
	case holders.isDecoded(held):
		return "v2Request"
	}
	return ""
}

func fieldNamesOf(fields *ast.StructType) map[string]bool {
	names := map[string]bool{}
	for _, field := range fields.Fields.List {
		if len(field.Names) == 0 {
			names[typeNameOf(field.Type)] = true
		}
		for _, name := range field.Names {
			names[name.Name] = true
		}
	}
	return names
}

func isReceiverIdent(expr ast.Expr, fn *ast.FuncDecl, locals judgedBodyLocals) bool {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return false
	}
	binding := locals.of(expr)
	return binding != nil && binding == fn.Recv.List[0].Names[0]
}

func isImportIdent(expr ast.Expr, imports map[string]bool, locals judgedBodyLocals) bool {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && imports[ident.Name] && locals.of(ident) == nil
}

func typeSwitchAssertOf(node *ast.TypeSwitchStmt) *ast.TypeAssertExpr {
	var expr ast.Expr
	switch assign := node.Assign.(type) {
	case *ast.AssignStmt:
		if len(assign.Rhs) == 1 {
			expr = assign.Rhs[0]
		}
	case *ast.ExprStmt:
		expr = assign.X
	}
	if expr == nil {
		return nil
	}
	assert, _ := ast.Unparen(expr).(*ast.TypeAssertExpr)
	return assert
}

func typeSwitchBoundName(node *ast.TypeSwitchStmt) string {
	if assign, ok := node.Assign.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 {
		if name, ok := assign.Lhs[0].(*ast.Ident); ok && name.Name != "_" {
			return name.Name
		}
	}
	return ""
}

func paramNamesOf(fn *ast.FuncDecl) []string {
	var names []string
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			names = append(names, "_")
		}
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
	}
	return names
}

type judgedBodyLocals map[*ast.Ident]*ast.Ident

type judgedBodyBlock struct {
	from, to token.Pos
	names    map[string]judgedBodyName
}

type judgedBodyName struct {
	binding *ast.Ident
	from    token.Pos
}

func judgedBodyLocalsOf(fn *ast.FuncDecl) judgedBodyLocals {
	locals := judgedBodyLocals{}
	var blocks []*judgedBodyBlock
	opened := map[*ast.BlockStmt]bool{}
	open := func(node ast.Node) {
		blocks = append(blocks, &judgedBodyBlock{from: node.Pos(), to: node.End(), names: map[string]judgedBodyName{}})
	}
	innermost := func(at token.Pos, name string) *judgedBodyBlock {
		var found *judgedBodyBlock
		for _, block := range blocks {
			declared, held := block.names[name]
			if block.from <= at && at < block.to && (name == "" || held && declared.from <= at) && (found == nil || block.from >= found.from) {
				found = block
			}
		}
		return found
	}
	declare := func(ident *ast.Ident, at, from token.Pos) {
		if ident.Name == "_" {
			return
		}
		innermost(at, "").names[ident.Name] = judgedBodyName{binding: ident, from: from}
		locals[ident] = ident
	}
	params := func(body *ast.BlockStmt, lists ...*ast.FieldList) {
		open(body)
		opened[body] = true
		for _, list := range lists {
			if list == nil {
				continue
			}
			for _, field := range list.List {
				for _, name := range field.Names {
					declare(name, body.Pos(), body.Pos())
				}
			}
		}
	}
	params(fn.Body, fn.Recv, fn.Type.Params, fn.Type.Results)
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			params(node.Body, node.Type.Params, node.Type.Results)
		case *ast.BlockStmt:
			if !opened[node] {
				open(node)
			}
		case *ast.RangeStmt:
			open(node)
			if node.Tok == token.DEFINE {
				for _, bound := range []ast.Expr{node.Key, node.Value} {
					if name, ok := bound.(*ast.Ident); ok {
						declare(name, node.Pos(), node.X.End())
					}
				}
			}
		case *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.CaseClause, *ast.CommClause:
			open(node)
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE {
				return true
			}
			block := innermost(node.Pos(), "")
			for _, lhs := range node.Lhs {
				name, ok := lhs.(*ast.Ident)
				if !ok || name.Name == "_" {
					continue
				}
				if declared, held := block.names[name.Name]; held {
					locals[name] = declared.binding
					continue
				}
				declare(name, node.Pos(), node.End())
			}
		case *ast.ValueSpec:
			for _, name := range node.Names {
				declare(name, node.Pos(), node.End())
			}
		case *ast.TypeSpec:
			declare(node.Name, node.Pos(), node.Name.Pos())
		}
		return true
	})
	named := map[*ast.Ident]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.SelectorExpr:
			named[node.Sel] = true
		case *ast.CompositeLit:
			for _, element := range node.Elts {
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok {
						named[key] = true
					}
				}
			}
		case *ast.LabeledStmt:
			named[node.Label] = true
		case *ast.BranchStmt:
			if node.Label != nil {
				named[node.Label] = true
			}
		case *ast.Field:
			for _, name := range node.Names {
				named[name] = true
			}
		case *ast.Ident:
			if named[node] || locals[node] != nil {
				return true
			}
			if block := innermost(node.Pos(), node.Name); block != nil {
				locals[node] = block.names[node.Name].binding
			}
		}
		return true
	})
	return locals
}

func (locals judgedBodyLocals) of(expr ast.Expr) *ast.Ident {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return nil
	}
	return locals[ident]
}
