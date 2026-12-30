package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

const airlockDir = envoyDir + "/internal/cipher/proxy"

var refusalDirs = []string{apiDir, approvalDir, airlockDir}

type writerKey struct{ recv, name string }

func (k writerKey) String() string {
	if k.recv == "" {
		return k.name
	}
	return k.recv + "." + k.name
}

var registeredWriters = map[string][]writerKey{
	apiDir:      {{"", "writeError"}, {"", "writePageRefusal"}, {"", "writeHoldRefusal"}, {"", "writeHoldNoRow"}, {"", "writePathRefusal"}, {"", "writeLifetimeRefusal"}, {"", "writeSuccessorRefusal"}, {"", "writeSessionRefusal"}},
	approvalDir: {{"", "writeMessage"}},
	airlockDir:  {{"Server", "refuse"}},
}

var forwardingWrites = map[string][]writerKey{
	apiDir:     {{"", "writeCarried"}},
	airlockDir: {{"statusWriter", "WriteHeader"}, {"plainWriter", "WriteHeader"}, {"answerWriter", "WriteHeader"}},
}

func checkRefusalWrites(root string) error {
	var problems []string
	for _, dir := range refusalDirs {
		src, err := parseDir(root, dir)
		if err != nil {
			return err
		}
		problems = append(problems, readWrites(src).check()...)
	}
	return refusedAt(problems)
}

type writes struct {
	src                     *source
	decls                   map[writerKey]*ast.FuncDecl
	calls                   []callSite
	assigned                map[*ast.FuncDecl]map[string][]assignment
	identUses, selectorUses map[string][]ast.Node
	netRefs                 []netRef
	httpNames               map[*ast.File]map[string]bool
	unnamedImports          []*ast.ImportSpec
	skipped                 map[*ast.FuncDecl]bool
	following               map[local]bool
	seen                    map[string]bool
	problems                []string
}

type scope struct {
	file *ast.File
	fn   *ast.FuncDecl
	lits []*ast.FuncLit
}

type callSite struct {
	call *ast.CallExpr
	scope
}

type assignment struct {
	name  *ast.Ident
	value ast.Expr
	scope
}

type local struct {
	fn   *ast.FuncDecl
	name string
}

type write struct{ what, at string }

type netRef struct {
	sel     *ast.SelectorExpr
	pointer bool
	scope
}

func readWrites(src *source) *writes {
	w := &writes{
		src:          src,
		decls:        map[writerKey]*ast.FuncDecl{},
		assigned:     map[*ast.FuncDecl]map[string][]assignment{},
		identUses:    map[string][]ast.Node{},
		selectorUses: map[string][]ast.Node{},
		httpNames:    map[*ast.File]map[string]bool{},
		skipped:      map[*ast.FuncDecl]bool{},
		following:    map[local]bool{},
		seen:         map[string]bool{},
	}
	for _, f := range src.files {
		w.httpNames[f] = map[string]bool{}
		for _, spec := range f.Imports {
			if path, _ := strconv.Unquote(spec.Path.Value); path != "net/http" {
				continue
			}
			switch {
			case spec.Name == nil:
				w.httpNames[f]["http"] = true
			case spec.Name.Name == "." || spec.Name.Name == "_":
				w.unnamedImports = append(w.unnamedImports, spec)
			default:
				w.httpNames[f][spec.Name.Name] = true
			}
		}
	}
	for _, f := range src.files {
		callee := map[ast.Node]bool{}
		declared := map[*ast.Ident]bool{}
		httpNames := w.httpNames[f]
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			switch x := n.(type) {
			case *ast.FuncDecl:
				declared[x.Name] = true
				if x.Body != nil {
					w.decls[keyOf(x)] = x
				}
			case *ast.Field:
				for _, name := range x.Names {
					declared[name] = true
				}
			case *ast.KeyValueExpr:
				if key, ok := x.Key.(*ast.Ident); ok {
					declared[key] = true
				}
			case *ast.LabeledStmt:
				declared[x.Label] = true
			case *ast.BranchStmt:
				if x.Label != nil {
					declared[x.Label] = true
				}
			case *ast.ValueSpec:
				for i, name := range x.Names {
					declared[name] = true
					switch {
					case len(x.Values) == len(x.Names):
						w.assign(stack, name, x.Values[i])
					case len(x.Values) > 0 || x.Type == nil:
						w.assign(stack, name, nil)
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					name, ok := lhs.(*ast.Ident)
					if !ok {
						continue
					}
					if x.Tok == token.DEFINE {
						declared[name] = true
					}
					if (x.Tok == token.DEFINE || x.Tok == token.ASSIGN) && len(x.Lhs) == len(x.Rhs) {
						w.assign(stack, name, x.Rhs[i])
					} else {
						w.assign(stack, name, nil)
					}
				}
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{x.Key, x.Value} {
					if name, ok := e.(*ast.Ident); ok {
						if x.Tok == token.DEFINE {
							declared[name] = true
						}
						w.assign(stack, name, nil)
					}
				}
			case *ast.IncDecStmt:
				if name, ok := x.X.(*ast.Ident); ok {
					w.assign(stack, name, nil)
				}
			case *ast.CallExpr:
				callee[x.Fun] = true
				w.calls = append(w.calls, callSite{call: x, scope: scopeOf(stack)})
			case *ast.SelectorExpr:
				declared[x.Sel] = true
				if !callee[x] {
					w.selectorUses[x.Sel.Name] = append(w.selectorUses[x.Sel.Name], x)
				}
				name := x.Sel.Name
				pkg, _ := x.X.(*ast.Ident)
				isNet := pkg != nil && httpNames[pkg.Name]
				_, named := netWrites[name]
				_, raw := rawWrites[name]
				if isNet && named || !callee[x] && (isNet && raw || name == "WriteHeader") {
					_, pointer := stack[len(stack)-2].(*ast.StarExpr)
					w.netRefs = append(w.netRefs, netRef{sel: x, pointer: pointer, scope: scopeOf(stack)})
				}
			case *ast.Ident:
				if !declared[x] && !callee[x] {
					w.identUses[x.Name] = append(w.identUses[x.Name], x)
				}
			}
			return true
		})
	}
	return w
}

func (w *writes) assign(stack []ast.Node, name *ast.Ident, value ast.Expr) {
	sc := scopeOf(stack)
	if sc.fn == nil {
		return
	}
	if w.assigned[sc.fn] == nil {
		w.assigned[sc.fn] = map[string][]assignment{}
	}
	w.assigned[sc.fn][name.Name] = append(w.assigned[sc.fn][name.Name], assignment{name: name, value: value, scope: sc})
}

func scopeOf(stack []ast.Node) scope {
	var sc scope
	for _, n := range stack {
		switch x := n.(type) {
		case *ast.File:
			sc.file = x
		case *ast.FuncDecl:
			sc.fn = x
		case *ast.FuncLit:
			sc.lits = append(sc.lits, x)
		}
	}
	return sc
}

func keyOf(fn *ast.FuncDecl) writerKey {
	k := writerKey{name: fn.Name.Name}
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return k
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	if id, ok := t.(*ast.Ident); ok {
		k.recv = id.Name
	}
	return k
}

func ordinaryGradeForwarder(dir string, fn *ast.FuncDecl) bool {
	return dir == apiDir && fn != nil && keyOf(fn) == (writerKey{"server", "ordinaryGradeGitHub"})
}

func ordinaryGradeForwardStatus(call *ast.CallExpr) bool {
	write, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || write.Sel.Name != "WriteHeader" || len(call.Args) != 1 {
		return false
	}
	status, ok := call.Args[0].(*ast.SelectorExpr)
	if !ok || status.Sel.Name != "Status" {
		return false
	}
	answer, ok := status.X.(*ast.Ident)
	if !ok || answer.Obj == nil {
		return false
	}
	binding, ok := answer.Obj.Decl.(*ast.AssignStmt)
	if !ok || binding.Tok != token.DEFINE || len(binding.Lhs) != 2 || len(binding.Rhs) != 1 {
		return false
	}
	first, ok := binding.Lhs[0].(*ast.Ident)
	if !ok || first.Obj != answer.Obj {
		return false
	}
	forward, ok := binding.Rhs[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	source, ok := forward.Fun.(*ast.SelectorExpr)
	if !ok || source.Sel.Name != "Forward" {
		return false
	}
	reader, ok := source.X.(*ast.Ident)
	return ok && reader.Name == "reader"
}

func (w *writes) check() []string {
	dir := w.src.dir
	for _, table := range []struct {
		name string
		keys []writerKey
	}{{"registeredWriters", registeredWriters[dir]}, {"forwardingWrites", forwardingWrites[dir]}} {
		for _, k := range table.keys {
			fn := w.decls[k]
			if fn == nil {
				w.refuse(fmt.Sprintf("%s declares no %s, which %s names", dir, k, table.name))
				continue
			}
			w.skipped[fn] = true
		}
	}
	for _, spec := range w.unnamedImports {
		w.refuse(fmt.Sprintf("%s: net/http is imported as %s, a write refgen cannot read, since it reads net/http's names only through the name a file imports it by; a refusal is written through %s", w.src.at(spec), spec.Name.Name, oneOf(registeredWriters[dir])))
	}
	for _, c := range w.calls {
		status, ok := w.rawWrite(c.call, c.scope)
		if !ok || w.skipped[c.fn] {
			continue
		}
		if ordinaryGradeForwarder(dir, c.fn) && ordinaryGradeForwardStatus(c.call) {
			continue
		}
		w.status(status, c.scope, write{what: w.src.text(c.call.Fun), at: w.src.at(c.call)})
	}
	for _, ref := range w.netRefs {
		if !w.skipped[ref.fn] {
			w.netName(ref)
		}
	}
	return w.problems
}

var rawWrites = map[string]struct{ args, status int }{
	"Error":           {3, 2},
	"Redirect":        {4, 3},
	"RedirectHandler": {2, 1},
}

func (w *writes) rawWrite(call *ast.CallExpr, sc scope) (ast.Expr, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	if sel.Sel.Name == "WriteHeader" && (len(call.Args) == 1 || len(call.Args) == 2) {
		return call.Args[len(call.Args)-1], true
	}
	if f, ok := rawWrites[sel.Sel.Name]; ok && w.isHTTP(sel, sc.file) && len(call.Args) == f.args {
		return call.Args[f.status], true
	}
	return nil, false
}

func (w *writes) isHTTP(sel *ast.SelectorExpr, file *ast.File) bool {
	pkg, ok := sel.X.(*ast.Ident)
	return ok && w.httpNames[file][pkg.Name]
}

const muxWrites = "a ServeMux, which writes a fixed 400, 404 or 405 of its own"

var netWrites = map[string]string{
	"NotFound":                 "writes a fixed 404",
	"NotFoundHandler":          "is a handler that writes a fixed 404",
	"StripPrefix":              "is a handler that writes a fixed 404 to a path without its prefix",
	"ServeContent":             "writes a status net/http chooses as it serves a range (412 or 416), a write refgen cannot read",
	"ServeFile":                "writes a status net/http chooses as it serves a file (400, 403, 404, 412 or 416), a write refgen cannot read",
	"ServeFileFS":              "writes a status net/http chooses as it serves a file (400, 403, 404, 412 or 416), a write refgen cannot read",
	"FileServer":               "is a handler that writes a status net/http chooses as it serves a file (403, 404, 412 or 416), a write refgen cannot read",
	"FileServerFS":             "is a handler that writes a status net/http chooses as it serves a file (403, 404, 412 or 416), a write refgen cannot read",
	"ServeMux":                 "builds " + muxWrites,
	"NewServeMux":              "builds " + muxWrites,
	"DefaultServeMux":          "is " + muxWrites,
	"Handle":                   "registers on http.DefaultServeMux, " + muxWrites,
	"HandleFunc":               "registers on http.DefaultServeMux, " + muxWrites,
	"CrossOriginProtection":    "is a CrossOriginProtection, whose Handler writes a fixed 403 of its own",
	"NewCrossOriginProtection": "builds a CrossOriginProtection, whose Handler writes a fixed 403 of its own",
}

var muxPorts = map[string]bool{apiDir: true, approvalDir: true}

func (w *writes) netName(ref netRef) {
	name := ref.sel.Sel.Name
	at, what, writers := w.src.at(ref.sel), w.src.text(ref.sel), oneOf(registeredWriters[w.src.dir])
	writes, named := netWrites[name]
	switch {
	case !named:
		w.refuse(fmt.Sprintf("%s: %s, outside a registered writer, is taken as a value, a write whose status refgen cannot read, since it cannot follow the value's calls; a refusal is written through %s", at, what, writers))
	case name != "ServeMux" || !ref.pointer:
		w.refuse(fmt.Sprintf("%s: %s, outside a registered writer, %s; a refusal is written through %s", at, what, writes, writers))
	case !muxPorts[w.src.dir]:
		w.refuse(fmt.Sprintf("%s: *%s, outside a registered writer, is a ServeMux the package is handed, which writes a fixed 400, 404 or 405 of its own that this port's recorder does not record, as only the API port's (answer.Middleware) records a handed mux's; a refusal is written through %s", at, what, writers))
	}
}

func (w *writes) status(e ast.Expr, sc scope, wr write) {
	switch x := e.(type) {
	case *ast.ParenExpr:
		w.status(x.X, sc, wr)
		return
	case *ast.BasicLit:
		if code, ok := intLit(x); ok {
			w.code(code, x, wr)
			return
		}
	case *ast.SelectorExpr:
		if code, ok := httpStatus[x.Sel.Name]; ok && w.isHTTP(x, sc.file) {
			w.code(code, x, wr)
			return
		}
	case *ast.Ident:
		w.name(x, sc, wr)
		return
	}
	w.unreadable(e, wr, "")
}

func (w *writes) name(id *ast.Ident, sc scope, wr write) {
	for i := len(sc.lits) - 1; i >= 0; i-- {
		if _, _, ok := paramAt(sc.lits[i].Type.Params, id.Name); ok {
			w.unreadable(id, wr, "it is a parameter of a function literal, whose calls refgen cannot read")
			return
		}
	}
	key := local{sc.fn, id.Name}
	if w.following[key] {
		return
	}
	w.following[key] = true
	defer delete(w.following, key)
	if sc.fn != nil {
		i, field, isParam := paramAt(sc.fn.Type.Params, id.Name)
		if isParam {
			w.callers(sc.fn, i, field, id, wr)
		}
		for _, a := range w.assigned[sc.fn][id.Name] {
			if a.value == nil {
				w.unreadable(a.name, wr, "refgen cannot tell which value it is assigned here")
				continue
			}
			w.status(a.value, a.scope, wr)
		}
		if isParam || len(w.assigned[sc.fn][id.Name]) > 0 {
			return
		}
	}
	if value, ok := w.constant(id.Name); ok {
		w.status(value, scope{file: w.src.fileOf(value)}, wr)
		return
	}
	w.unreadable(id, wr, "")
}

func (w *writes) callers(fn *ast.FuncDecl, i int, field *ast.Field, id *ast.Ident, wr write) {
	key := keyOf(fn)
	if _, variadic := field.Type.(*ast.Ellipsis); variadic {
		w.unreadable(id, wr, fmt.Sprintf("it is the variadic parameter of %s", key))
		return
	}
	if ast.IsExported(key.name) {
		w.unreadable(id, wr, fmt.Sprintf("it is a parameter of %s, which is exported, so not every call of it is in this package", key))
		return
	}
	uses := w.identUses[key.name]
	if fn.Recv != nil {
		uses = w.selectorUses[key.name]
	}
	if len(uses) > 0 {
		w.unreadable(id, wr, fmt.Sprintf("it is a parameter of %s, which %s takes as a value, so not every call of it can be read", key, w.src.at(uses[0])))
		return
	}
	for _, c := range w.calls {
		if !calls(c.call, fn) || w.skipped[c.fn] {
			continue
		}
		if i >= len(c.call.Args) {
			w.unreadable(c.call, wr, fmt.Sprintf("this call of %s passes nothing refgen can read for %s", key, id.Name))
			continue
		}
		w.status(c.call.Args[i], c.scope, wr)
	}
}

func calls(call *ast.CallExpr, fn *ast.FuncDecl) bool {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return fn.Recv == nil && f.Name == fn.Name.Name
	case *ast.SelectorExpr:
		return fn.Recv != nil && f.Sel.Name == fn.Name.Name
	}
	return false
}

func paramAt(params *ast.FieldList, name string) (int, *ast.Field, bool) {
	if params == nil {
		return 0, nil, false
	}
	i := 0
	for _, field := range params.List {
		if len(field.Names) == 0 {
			i++
			continue
		}
		for _, n := range field.Names {
			if n.Name == name {
				return i, field, true
			}
			i++
		}
	}
	return 0, nil, false
}

func (w *writes) constant(name string) (ast.Expr, bool) {
	for spec := range w.src.specs(token.CONST) {
		vs := spec.(*ast.ValueSpec)
		for i, n := range vs.Names {
			if n.Name == name && i < len(vs.Values) {
				return vs.Values[i], true
			}
		}
	}
	return nil, false
}

func (w *writes) code(code int, e ast.Expr, wr write) {
	if code < 400 || code > 499 {
		return
	}
	at, writers := w.src.at(e), oneOf(registeredWriters[w.src.dir])
	if at == wr.at {
		w.refuse(fmt.Sprintf("%s: %s writes %d outside a registered writer; a refusal is written through %s", at, wr.what, code, writers))
		return
	}
	w.refuse(fmt.Sprintf("%s: %s is %d, which %s at %s writes outside a registered writer; a refusal is written through %s", at, w.src.text(e), code, wr.what, wr.at, writers))
}

func (w *writes) unreadable(e ast.Expr, wr write, why string) {
	if why != "" {
		why = ": " + why
	}
	at := w.src.at(e)
	if at == wr.at {
		w.refuse(fmt.Sprintf("%s: %s writes %s, a status refgen cannot read as a constant%s", at, wr.what, w.src.text(e), why))
		return
	}
	w.refuse(fmt.Sprintf("%s: %s, which %s at %s writes, is a status refgen cannot read as a constant%s", at, w.src.text(e), wr.what, wr.at, why))
}

func (w *writes) refuse(problem string) {
	if !w.seen[problem] {
		w.seen[problem] = true
		w.problems = append(w.problems, problem)
	}
}

func oneOf(keys []writerKey) string {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.String()
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}
