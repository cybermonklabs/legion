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
	"strconv"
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
	name        string
	declared    []string
	union       bool
	judge       string
	bodyTargets string
}

func (each judgedBodyRoute) shape() judgedBodyShape {
	shape := judgedBodyShape{name: each.name, union: len(each.route.Body.Arms) > 0, judge: judgeFuncKey(each.judged.judge)}
	for _, body := range decodableBodies(each.route.Body) {
		if name := sourceTypeName(reflect.TypeOf(body)); !slices.Contains(shape.declared, name) {
			shape.declared = append(shape.declared, name)
		}
	}
	if each.judged.bodyTargets != nil {
		shape.bodyTargets = judgeFuncKey(each.judged.bodyTargets)
	}
	return shape
}

func (shape judgedBodyShape) roots() []string {
	if shape.bodyTargets == "" {
		return []string{shape.judge}
	}
	return []string{shape.judge, shape.bodyTargets}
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
		walk := &judgedBodyWalk{sources: sources, route: shape.name, bodyTargets: shape.bodyTargets, seen: map[string]bool{}}
		for _, root := range shape.roots() {
			fn := sources.funcs[root]
			if fn == nil {
				faults = append(faults, shape.name+": its judge "+root+" is in none of the files the test reads (judgeBodySources)")
				continue
			}
			walk.function(root, stepHoldersOf(fn))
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
	steps, decoded, bodies, routed map[string]bool
	scoped                         []judgedBodyScope
}

type judgedBodyScope struct {
	name     string
	from, to token.Pos
}

func newJudgedBodyHolders() judgedBodyHolders {
	return judgedBodyHolders{steps: map[string]bool{}, decoded: map[string]bool{}, bodies: map[string]bool{}, routed: map[string]bool{}}
}

func stepHoldersOf(fn *ast.FuncDecl) judgedBodyHolders {
	holders := newJudgedBodyHolders()
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			switch typeNameOf(field.Type) {
			case "ruleStep":
				holders.steps[name.Name] = true
				holders.routed[name.Name] = true
			case "v2Request":
				holders.decoded[name.Name] = true
			}
		}
	}
	return holders
}

func (h judgedBodyHolders) clone() judgedBodyHolders {
	return judgedBodyHolders{steps: maps.Clone(h.steps), decoded: maps.Clone(h.decoded), bodies: maps.Clone(h.bodies), routed: maps.Clone(h.routed),
		scoped: slices.Clone(h.scoped)}
}

func (h judgedBodyHolders) signature() string {
	var parts []string
	for kind, names := range map[string]map[string]bool{"step": h.steps, "decoded": h.decoded, "body": h.bodies, "routed": h.routed} {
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
	sources     judgeBodySourceSet
	route       string
	bodyTargets string
	seen        map[string]bool
	reads       []judgedBodyRead
	faults      []string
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
	args := call.Args
	var key string
	var receiver ast.Expr
	throughValue := false
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		binding := locals.of(fun)
		switch {
		case binding != nil:
			routeKey, holdsTargets := bodyTargetsKeyOf(locals.once(binding), locals)
			switch {
			case !holdsTargets:
				w.fault(handed + ", a local function value, which the walk cannot follow")
				return
			case !w.isRouteKey(routeKey, holders, locals):
				w.fault(handed + ", which holds judgedRoutes[" + types.ExprString(routeKey) + "].bodyTargets, a key the walk cannot tie to its route")
				return
			case w.bodyTargets == "":
				return
			}
			key, throughValue = w.bodyTargets, true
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
	if throughValue && callee.Recv != nil && len(args) > 0 {
		receiver, args = args[0], args[1:]
	}
	given := newJudgedBodyHolders()
	hand := func(name string, value ast.Expr) {
		given.handFrom(holders, name, value)
		if w.routedStep(value, holders, locals) {
			given.routed[name] = true
		}
	}
	params := paramNamesOf(callee)
	for index, arg := range args {
		if len(params) == 0 {
			break
		}
		hand(params[min(index, len(params)-1)], arg)
	}
	if receiver != nil && callee.Recv != nil && len(callee.Recv.List) > 0 && len(callee.Recv.List[0].Names) > 0 {
		hand(callee.Recv.List[0].Names[0].Name, receiver)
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

func bodyTargetsKeyOf(expr ast.Expr, locals judgedBodyLocals) (ast.Expr, bool) {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "bodyTargets" {
		return nil, false
	}
	index, ok := ast.Unparen(selector.X).(*ast.IndexExpr)
	if !ok {
		return nil, false
	}
	routes, ok := ast.Unparen(index.X).(*ast.Ident)
	if !ok || routes.Name != "judgedRoutes" || locals.of(routes) != nil {
		return nil, false
	}
	return index.Index, true
}

func (w *judgedBodyWalk) isRouteKey(key ast.Expr, holders judgedBodyHolders, locals judgedBodyLocals) bool {
	switch key := ast.Unparen(key).(type) {
	case *ast.BasicLit:
		name, err := strconv.Unquote(key.Value)
		return key.Kind == token.STRING && err == nil && name == w.route
	case *ast.Ident:
		binding := locals.of(key)
		return binding != nil && w.isRouteKey(locals.once(binding), holders, locals)
	case *ast.BinaryExpr:
		method, ok := ast.Unparen(key.X).(*ast.BinaryExpr)
		if key.Op != token.ADD || !ok || method.Op != token.ADD {
			return false
		}
		space, ok := ast.Unparen(method.Y).(*ast.BasicLit)
		return ok && space.Value == `" "` && w.isStepRouteField(method.X, "Method", holders, locals) && w.isStepRouteField(key.Y, "Pattern", holders, locals)
	}
	return false
}

func (w *judgedBodyWalk) isStepRouteField(expr ast.Expr, field string, holders judgedBodyHolders, locals judgedBodyLocals) bool {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != field {
		return false
	}
	route, ok := ast.Unparen(selector.X).(*ast.SelectorExpr)
	return ok && route.Sel.Name == "route" && w.routedStep(route.X, holders, locals)
}

func (w *judgedBodyWalk) routedStep(expr ast.Expr, holders judgedBodyHolders, locals judgedBodyLocals) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.UnaryExpr:
		return expr.Op == token.AND && w.routedStep(expr.X, holders, locals)
	case *ast.StarExpr:
		return w.routedStep(expr.X, holders, locals)
	case *ast.Ident:
		binding := locals.of(expr)
		switch {
		case binding == nil || locals.routeChanged || locals.writes[binding] != 1 || locals.routeWrites[binding]:
			return false
		case locals.params[binding]:
			return holders.routed[binding.Name]
		}
		value := locals.values[binding]
		return value != nil && w.routedStep(value, holders, locals)
	}
	return false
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

type judgedBodyLocals struct {
	bindings     map[*ast.Ident]*ast.Ident
	values       map[*ast.Ident]ast.Expr
	writes       map[*ast.Ident]int
	params       map[*ast.Ident]bool
	routeWrites  map[*ast.Ident]bool
	routeAliases map[*ast.Ident]bool
	routeChanged bool
}

type judgedBodyBlock struct {
	from, to token.Pos
	names    map[string]judgedBodyName
}

type judgedBodyName struct {
	binding *ast.Ident
	from    token.Pos
}

func judgedBodyLocalsOf(fn *ast.FuncDecl) judgedBodyLocals {
	locals := judgedBodyLocals{bindings: map[*ast.Ident]*ast.Ident{}, values: map[*ast.Ident]ast.Expr{}, writes: map[*ast.Ident]int{},
		params: map[*ast.Ident]bool{}, routeWrites: map[*ast.Ident]bool{}, routeAliases: map[*ast.Ident]bool{}}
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
	declare := func(ident *ast.Ident, at, from token.Pos, value ast.Expr) {
		if ident.Name == "_" {
			return
		}
		innermost(at, "").names[ident.Name] = judgedBodyName{binding: ident, from: from}
		locals.bindings[ident] = ident
		locals.writes[ident]++
		if value != nil {
			locals.values[ident] = value
		}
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
					declare(name, body.Pos(), body.Pos(), nil)
				}
			}
		}
	}
	params(fn.Body, fn.Recv, fn.Type.Params, fn.Type.Results)
	for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				locals.params[name] = true
			}
		}
	}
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
						declare(name, node.Pos(), node.X.End(), nil)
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
			for index, lhs := range node.Lhs {
				name, ok := lhs.(*ast.Ident)
				if !ok || name.Name == "_" {
					continue
				}
				if declared, held := block.names[name.Name]; held {
					locals.bindings[name] = declared.binding
					locals.writes[declared.binding]++
					continue
				}
				var value ast.Expr
				if len(node.Lhs) == len(node.Rhs) {
					value = node.Rhs[index]
				}
				declare(name, node.Pos(), node.End(), value)
			}
		case *ast.ValueSpec:
			for index, name := range node.Names {
				var value ast.Expr
				if len(node.Names) == len(node.Values) {
					value = node.Values[index]
				}
				declare(name, node.Pos(), node.End(), value)
			}
		case *ast.TypeSpec:
			declare(node.Name, node.Pos(), node.Name.Pos(), nil)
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
			if named[node] || locals.bindings[node] != nil {
				return true
			}
			if block := innermost(node.Pos(), node.Name); block != nil {
				locals.bindings[node] = block.names[node.Name].binding
			}
		}
		return true
	})
	alias := func(name, value ast.Expr) {
		if binding := locals.of(name); binding != nil && locals.holdsRoute(value) {
			locals.routeAliases[binding] = true
		}
	}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) == len(node.Rhs) {
				for index, lhs := range node.Lhs {
					alias(lhs, node.Rhs[index])
				}
			}
		case *ast.ValueSpec:
			if len(node.Names) == len(node.Values) {
				for index, name := range node.Names {
					alias(name, node.Values[index])
				}
			}
		}
		return true
	})
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		var written []ast.Expr
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok != token.DEFINE {
				written = node.Lhs
			}
		case *ast.IncDecStmt:
			written = []ast.Expr{node.X}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				written = []ast.Expr{node.X}
			}
		case *ast.RangeStmt:
			if node.Tok == token.ASSIGN {
				written = []ast.Expr{node.Key, node.Value}
			}
		}
		for _, expr := range written {
			if binding := locals.of(expr); binding != nil {
				locals.writes[binding]++
			}
			if root, throughRoute := routeWriteRoot(expr); throughRoute {
				if binding := locals.of(root); binding != nil {
					locals.routeWrites[binding] = true
				}
			}
			locals.routeChanged = locals.routeChanged || locals.writesThroughRoute(expr)
		}
		return true
	})
	return locals
}

func routeWriteRoot(expr ast.Expr) (*ast.Ident, bool) {
	throughRoute := false
	for {
		switch written := ast.Unparen(expr).(type) {
		case *ast.SelectorExpr:
			throughRoute = throughRoute || written.Sel.Name == "route"
			expr = written.X
		case *ast.StarExpr:
			expr = written.X
		case *ast.IndexExpr:
			expr = written.X
		case *ast.Ident:
			return written, throughRoute
		default:
			return nil, false
		}
	}
}

func (locals judgedBodyLocals) holdsRoute(expr ast.Expr) bool {
	switch held := ast.Unparen(expr).(type) {
	case *ast.SelectorExpr:
		return held.Sel.Name == "route"
	case *ast.Ident:
		return locals.routeAliases[locals.of(held)]
	}
	return false
}

func (locals judgedBodyLocals) writesThroughRoute(written ast.Expr) bool {
	for {
		switch through := ast.Unparen(written).(type) {
		case *ast.SelectorExpr:
			written = through.X
		case *ast.StarExpr:
			written = through.X
		case *ast.IndexExpr:
			written = through.X
		default:
			return false
		}
		if locals.holdsRoute(written) {
			return true
		}
	}
}

func (locals judgedBodyLocals) of(expr ast.Expr) *ast.Ident {
	ident, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return nil
	}
	return locals.bindings[ident]
}

func (locals judgedBodyLocals) once(binding *ast.Ident) ast.Expr {
	if locals.writes[binding] != 1 {
		return nil
	}
	return locals.values[binding]
}
