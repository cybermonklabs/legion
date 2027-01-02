package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	listenerClientPath = "github.com/sjawhar/envoy/listenerclient"
	agentSocketPath    = "github.com/sjawhar/envoy/agentsocket"
	listenerWirePath   = "github.com/sjawhar/envoy/listenerwire"
)

type lintPackage struct {
	name  string
	path  string
	fset  *token.FileSet
	files []*ast.File
	funcs map[string]*ast.FuncDecl
	types map[string]*ast.TypeSpec
}

func parsePackage(t *testing.T, name, dir string) *lintPackage {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(testcheckout.In(t, dir), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	p := &lintPackage{name: name, path: dir, fset: token.NewFileSet(), funcs: map[string]*ast.FuncDecl{}, types: map[string]*ast.TypeSpec{}}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(p.fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if file.Name.Name != name {
			continue
		}
		p.files = append(p.files, file)
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				p.funcs[funcKey(decl)] = decl
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if spec, ok := spec.(*ast.TypeSpec); ok {
						p.types[spec.Name.Name] = spec
					}
				}
			}
		}
	}
	if len(p.files) == 0 {
		t.Fatalf("%s holds no file of package %s: UNKNOWN", dir, name)
	}
	return p
}

func funcKey(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	return receiverName(decl.Recv.List[0].Type) + "." + decl.Name.Name
}

func receiverName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return receiverName(expr.X)
	case *ast.IndexExpr:
		return receiverName(expr.X)
	case *ast.IndexListExpr:
		return receiverName(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return ""
}

func importName(file *ast.File, path string) string {
	for _, spec := range file.Imports {
		if value, _ := strconv.Unquote(spec.Path.Value); value == path {
			if spec.Name != nil {
				return spec.Name.Name
			}
			return path[strings.LastIndex(path, "/")+1:]
		}
	}
	return ""
}

func qualified(p *lintPackage, file *ast.File, expr ast.Expr) string {
	q := func(inner ast.Expr) string { return qualified(p, file, inner) }
	switch expr := expr.(type) {
	case *ast.Ident:
		if _, declared := p.types[expr.Name]; declared {
			return p.path + "." + expr.Name
		}
		return expr.Name
	case *ast.StarExpr:
		return "*" + q(expr.X)
	case *ast.ParenExpr:
		return q(expr.X)
	case *ast.ArrayType:
		if expr.Len == nil {
			return "[]" + q(expr.Elt)
		}
		return "[" + types.ExprString(expr.Len) + "]" + q(expr.Elt)
	case *ast.MapType:
		return "map[" + q(expr.Key) + "]" + q(expr.Value)
	case *ast.SelectorExpr:
		if ident, ok := expr.X.(*ast.Ident); ok {
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if importName(file, path) == ident.Name {
					return path + "." + expr.Sel.Name
				}
			}
		}
	case *ast.IndexExpr:
		return q(expr.X) + "[" + q(expr.Index) + "]"
	case *ast.IndexListExpr:
		args := make([]string, len(expr.Indices))
		for i, index := range expr.Indices {
			args[i] = q(index)
		}
		return q(expr.X) + "[" + strings.Join(args, ", ") + "]"
	}
	return types.ExprString(expr)
}

type scope struct {
	lint   *wireLint
	pkg    *lintPackage
	file   *ast.File
	locals map[string]string
}

func (s *scope) typeOf(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return s.locals[expr.Name]
	case *ast.ParenExpr:
		return s.typeOf(expr.X)
	case *ast.UnaryExpr:
		if expr.Op == token.AND {
			if inner := s.typeOf(expr.X); inner != "" {
				return "*" + inner
			}
		}
	case *ast.StarExpr:
		return strings.TrimPrefix(s.typeOf(expr.X), "*")
	case *ast.CompositeLit:
		if expr.Type != nil {
			return qualified(s.pkg, s.file, expr.Type)
		}
	case *ast.SelectorExpr:
		owner := strings.TrimPrefix(s.typeOf(expr.X), "*")
		if field := s.lint.field(owner, expr.Sel.Name); field != "" {
			return field
		}
	case *ast.CallExpr:
		if results := s.lint.results(s, expr); len(results) > 0 {
			return results[0]
		}
	}
	return ""
}

func (s *scope) bind(names []*ast.Ident, typ ast.Expr) {
	for _, name := range names {
		s.locals[name.Name] = qualified(s.pkg, s.file, typ)
	}
}

func (s *scope) assign(lhs []ast.Expr, rhs []ast.Expr) {
	if len(rhs) == 1 && len(lhs) > 1 {
		if call, ok := rhs[0].(*ast.CallExpr); ok {
			for i, result := range s.lint.results(s, call) {
				if i < len(lhs) {
					if ident, ok := lhs[i].(*ast.Ident); ok && result != "" {
						s.locals[ident.Name] = result
					}
				}
			}
		}
		return
	}
	for i, left := range lhs {
		if ident, ok := left.(*ast.Ident); ok && i < len(rhs) {
			if typ := s.typeOf(rhs[i]); typ != "" {
				s.locals[ident.Name] = typ
			}
		}
	}
}

type wireLint struct {
	packages map[string]*lintPackage
	wire     *lintPackage
	problems []string
	sites    []string
}

func (l *wireLint) problem(p *lintPackage, pos token.Pos, format string, args ...any) {
	l.problems = append(l.problems, p.fset.Position(pos).String()+": "+fmt.Sprintf(format, args...))
}

func (l *wireLint) field(owner, name string) string {
	at := strings.LastIndex(owner, ".")
	if at < 0 {
		return ""
	}
	p, ok := l.packages[owner[:at]]
	if !ok {
		return ""
	}
	spec, ok := p.types[strings.SplitN(owner[at+1:], "[", 2)[0]]
	if !ok {
		return ""
	}
	structType, ok := spec.Type.(*ast.StructType)
	if !ok {
		return ""
	}
	for _, field := range structType.Fields.List {
		for _, fieldName := range field.Names {
			if fieldName.Name == name {
				return qualified(p, fileOf(p, spec), field.Type)
			}
		}
	}
	return ""
}

func fileOf(p *lintPackage, node ast.Node) *ast.File {
	for _, file := range p.files {
		if file.Pos() <= node.Pos() && node.End() <= file.End() {
			return file
		}
	}
	return p.files[0]
}

func (l *wireLint) results(s *scope, call *ast.CallExpr) []string {
	fun := call.Fun
	if index, ok := fun.(*ast.IndexExpr); ok {
		fun = index.X
	}
	var p *lintPackage
	var key string
	switch fun := fun.(type) {
	case *ast.Ident:
		p, key = s.pkg, fun.Name
	case *ast.SelectorExpr:
		if ident, ok := fun.X.(*ast.Ident); ok {
			for path, candidate := range l.packages {
				if importName(s.file, path) == ident.Name && s.locals[ident.Name] == "" {
					p, key = candidate, fun.Sel.Name
				}
			}
		}
		if p == nil {
			owner := strings.TrimPrefix(s.typeOf(fun.X), "*")
			at := strings.LastIndex(owner, ".")
			if at < 0 {
				return nil
			}
			p, key = l.packages[owner[:at]], strings.SplitN(owner[at+1:], "[", 2)[0]+"."+fun.Sel.Name
		}
	}
	if p == nil {
		return nil
	}
	decl, ok := p.funcs[key]
	if !ok || decl.Type.Results == nil {
		return nil
	}
	var out []string
	file := fileOf(p, decl)
	for _, field := range decl.Type.Results.List {
		for range max(len(field.Names), 1) {
			out = append(out, qualified(p, file, field.Type))
		}
	}
	return out
}

func (l *wireLint) walk(p *lintPackage, visit func(*scope, ast.Node)) {
	for _, file := range p.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			s := &scope{lint: l, pkg: p, file: file, locals: map[string]string{}}
			for _, list := range []*ast.FieldList{fn.Recv, fn.Type.Params, fn.Type.Results} {
				if list != nil {
					for _, field := range list.List {
						s.bind(field.Names, field.Type)
					}
				}
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.ValueSpec:
					if node.Type != nil {
						s.bind(node.Names, node.Type)
					} else {
						lhs := make([]ast.Expr, len(node.Names))
						for i, name := range node.Names {
							lhs[i] = name
						}
						s.assign(lhs, node.Values)
					}
				case *ast.AssignStmt:
					s.assign(node.Lhs, node.Rhs)
				case *ast.RangeStmt:
					if ident, ok := node.Value.(*ast.Ident); ok {
						element := s.typeOf(node.X)
						element = strings.TrimPrefix(element, "[]")
						s.locals[ident.Name] = element
					}
				}
				visit(s, node)
				return true
			})
		}
	}
}

func (l *wireLint) allowed(typ, owner string) bool {
	typ = strings.TrimLeft(typ, "*")
	for strings.HasPrefix(typ, "[]") {
		typ = strings.TrimLeft(strings.TrimPrefix(typ, "[]"), "*")
	}
	switch typ {
	case "string", "int", "int64", "uint64", "bool", "byte", "error", "context.Context", "encoding/json.RawMessage", "struct{}":
		return true
	}
	if strings.HasPrefix(typ, "func(") {
		return true
	}
	if inner, ok := strings.CutPrefix(typ, listenerClientPath+".Result["); ok {
		return l.allowed(strings.TrimSuffix(inner, "]"), owner)
	}
	if name, ok := strings.CutPrefix(typ, listenerClientPath+"."); ok && owner == listenerWirePath {
		return l.assembled(l.packages[listenerClientPath], name, owner)
	}
	return strings.HasPrefix(typ, owner+".")
}

func (l *wireLint) assembled(p *lintPackage, name, owner string) bool {
	spec, ok := p.types[name]
	if !ok {
		return false
	}
	structType, ok := spec.Type.(*ast.StructType)
	if !ok {
		return false
	}
	for _, field := range structType.Fields.List {
		if !l.allowed(qualified(p, fileOf(p, spec), field.Type), owner) {
			return false
		}
	}
	return true
}

func (l *wireLint) checkMethod(owner *lintPackage, key, body string, site string) {
	decl, ok := owner.funcs[key]
	if !ok {
		l.problems = append(l.problems, fmt.Sprintf("%s calls %s.%s, which the lint cannot find", site, owner.name, key))
		return
	}
	file := fileOf(owner, decl)
	for _, list := range []*ast.FieldList{decl.Type.Params, decl.Type.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			if typ := qualified(owner, file, field.Type); !l.allowed(typ, body) {
				l.problem(owner, field.Pos(), "%s (called at %s) takes or returns %s, which is not a type of %s", key, site, typ, body)
			}
		}
	}
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		index, ok := node.(*ast.IndexExpr)
		if !ok {
			return true
		}
		if ident, ok := index.X.(*ast.Ident); ok && (ident.Name == "call" || ident.Name == "decode" || ident.Name == "list") {
			if typ := qualified(owner, file, index.Index); !l.allowed(typ, body) {
				l.problem(owner, index.Pos(), "%s[%s] in %s carries a body that is not a type of %s", ident.Name, typ, key, body)
			}
		}
		return true
	})
}

func (l *wireLint) callSites(p *lintPackage) {
	l.walk(p, func(s *scope, node ast.Node) {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		receiver := strings.TrimPrefix(s.typeOf(selector.X), "*")
		site := p.fset.Position(call.Pos()).String()
		switch receiver {
		case listenerClientPath + ".Caller", listenerClientPath + ".Client":
			l.sites = append(l.sites, site+" "+receiver+"."+selector.Sel.Name)
			l.checkMethod(l.packages[listenerClientPath], strings.TrimPrefix(receiver, listenerClientPath+".")+"."+selector.Sel.Name, listenerWirePath, site)
		case agentSocketPath + ".Client":
			l.sites = append(l.sites, site+" "+receiver+"."+selector.Sel.Name)
			l.checkMethod(l.packages[agentSocketPath], "Client."+selector.Sel.Name, agentSocketPath, site)
		}
	})
}

func (l *wireLint) jsonSites(p *lintPackage, decodesNeedWire bool) {
	l.walk(p, func(s *scope, node ast.Node) {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		var target ast.Expr
		decode := false
		if ident, ok := selector.X.(*ast.Ident); ok && importName(s.file, "encoding/json") == ident.Name {
			switch {
			case selector.Sel.Name == "Unmarshal" && len(call.Args) == 2:
				target, decode = call.Args[1], true
			case selector.Sel.Name == "Marshal" && len(call.Args) == 1:
				target = call.Args[0]
			}
		}
		if selector.Sel.Name == "Decode" && len(call.Args) == 1 {
			if inner, ok := selector.X.(*ast.CallExpr); ok {
				if newDecoder, ok := inner.Fun.(*ast.SelectorExpr); ok && newDecoder.Sel.Name == "NewDecoder" {
					target, decode = call.Args[0], true
				}
			}
		}
		if target == nil {
			return
		}
		typ := strings.TrimLeft(s.typeOf(target), "*")
		element := strings.TrimLeft(strings.TrimPrefix(typ, "[]"), "*")
		switch {
		case strings.HasPrefix(element, "map["):
			l.problem(p, call.Pos(), "%s.%s carries a body through %s", "json", selector.Sel.Name, typ)
		case decode && decodesNeedWire && strings.HasPrefix(element, "struct{"):
			l.problem(p, call.Pos(), "json.%s decodes a listener answer into %s, not a listenerwire type", selector.Sel.Name, typ)
		}
	})
}

func (l *wireLint) copies(p *lintPackage) {
	wire := map[string]string{}
	for name, spec := range l.wire.types {
		if structType, ok := spec.Type.(*ast.StructType); ok {
			for _, key := range structKeys(structType) {
				wire[key] = name
			}
		}
	}
	for _, file := range p.files {
		ast.Inspect(file, func(node ast.Node) bool {
			structType, ok := node.(*ast.StructType)
			if !ok {
				return true
			}
			for _, key := range structKeys(structType) {
				if name, copied := wire[key]; copied {
					l.problem(p, structType.Pos(), "a struct copies listenerwire.%s (%s)", name, key)
				}
			}
			return true
		})
	}
}

func structKeys(structType *ast.StructType) []string {
	var tags, names []string
	for _, field := range structType.Fields.List {
		for _, name := range field.Names {
			names = append(names, name.Name)
			tag := name.Name
			if field.Tag != nil {
				value, _ := strconv.Unquote(field.Tag.Value)
				if json, _, _ := strings.Cut(reflect.StructTag(value).Get("json"), ","); json != "" {
					tag = json
				}
			}
			tags = append(tags, tag)
		}
	}
	if len(names) < 2 {
		return nil
	}
	slices.Sort(tags)
	slices.Sort(names)
	return []string{"json " + strings.Join(tags, ","), "fields " + strings.Join(names, ",")}
}

// TestEnvoyBodiesAreWireTypes is c-types parts (1) to (4) over ./packages/envoy/cmd/envoy: it
// finds the listener and socket bodies through the calls that cmd/envoy and envoyops make, checks
// each is a type of listenerwire (socket bodies: agentsocket), refuses a body carried through a map
// or through a struct that copies a wire type, and checks what the command links.
func TestEnvoyBodiesAreWireTypes(t *testing.T) {
	l := &wireLint{packages: map[string]*lintPackage{}}
	for _, p := range []*lintPackage{
		parsePackage(t, "main", "."),
		parsePackage(t, "envoyops", "../../envoyops"),
		parsePackage(t, "listenerclient", "../../listenerclient"),
		parsePackage(t, "agentsocket", "../../agentsocket"),
		parsePackage(t, "listenerwire", "../../listenerwire"),
	} {
		p.path = "github.com/sjawhar/envoy/" + strings.TrimPrefix(p.path, "../../")
		if p.name == "main" {
			p.path = "github.com/sjawhar/envoy/cmd/envoy"
		}
		l.packages[p.path] = p
	}
	l.wire = l.packages[listenerWirePath]
	for _, path := range []string{"github.com/sjawhar/envoy/cmd/envoy", "github.com/sjawhar/envoy/envoyops"} {
		l.callSites(l.packages[path])
	}
	listener, socket := 0, 0
	for _, site := range l.sites {
		if strings.Contains(site, agentSocketPath+".Client.") {
			socket++
		} else {
			listener++
		}
	}
	t.Logf("%d listener and %d socket call sites:\n%s", listener, socket, strings.Join(l.sites, "\n"))
	if listener == 0 || socket == 0 {
		t.Fatalf("the lint found %d listener and %d socket call sites from cmd/envoy and envoyops: UNKNOWN", listener, socket)
	}
	for path, p := range l.packages {
		if path == listenerWirePath {
			continue
		}
		l.jsonSites(p, path != agentSocketPath)
		if path != listenerClientPath && path != agentSocketPath {
			l.copies(p)
		}
	}
	for _, problem := range l.problems {
		t.Error(problem)
	}

	listenerAPI := parsePackage(t, "main", "../listener")
	if _, restored := listenerAPI.types["roleSetResponse"]; restored {
		t.Errorf("cmd/listener declares roleSetResponse; the listener must answer with listenerwire.RoleSetResponse")
	}

	linked := linkedPackages(t, cmdtest.Build(t, "envoy"))
	if !linksPackage(linked, listenerWirePath) {
		t.Fatalf("envoy links no function of %s: UNKNOWN", listenerWirePath)
	}
	for _, server := range []string{"github.com/sjawhar/envoy/internal/dispatch", "github.com/sjawhar/envoy/cmd/listener"} {
		if linksPackage(linked, server) {
			t.Errorf("envoy links %s", server)
		}
	}
	if _, bazel := os.LookupEnv("TEST_SRCDIR"); bazel {
		t.Log("under Bazel no go command: the link check reads the built envoy's function table only")
		return
	}
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, listenerWirePath) {
		t.Fatalf("go list -deps lists %d packages and not %s: UNKNOWN", len(deps), listenerWirePath)
	}
	for _, dep := range deps {
		if strings.HasPrefix(dep, "github.com/sjawhar/envoy/internal/dispatch/") || strings.HasPrefix(dep, "github.com/sjawhar/envoy/cmd/listener") {
			t.Errorf("go list -deps lists %s", dep)
		}
	}
}

// TestEachStoredAnswerOfTheScriptsIsTheListenersBytes: every 202 answer with an event_id that a
// script's fake listener gives is the bytes the listener writes for a
// listenerwire.KeptSendResponse or a listenerwire.PublishResponse, so none has a state member. A
// 202 with no event_id is a broken answer on purpose and is left out.
func TestEachStoredAnswerOfTheScriptsIsTheListenersBytes(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join("testdata", "*", "*.txtar"))
	if err != nil || len(scripts) == 0 {
		t.Fatalf("scripts %v (%v): UNKNOWN", scripts, err)
	}
	found := 0
	for _, script := range scripts {
		files := scriptFiles(t, script)
		for name, data := range files {
			var answers []struct {
				Status   int    `json:"status"`
				BodyFile string `json:"body_file"`
			}
			if !strings.HasSuffix(name, ".route") || json.Unmarshal(data, &answers) != nil {
				continue
			}
			for _, answer := range answers {
				body := bytes.TrimSpace(files[answer.BodyFile])
				var probe struct {
					EventID string          `json:"event_id"`
					State   json.RawMessage `json:"state"`
				}
				if answer.Status != http.StatusAccepted || json.Unmarshal(body, &probe) != nil || probe.EventID == "" {
					continue
				}
				found++
				if probe.State != nil || !listenerBytes[listenerwire.KeptSendResponse](body) && !listenerBytes[listenerwire.PublishResponse](body) {
					t.Errorf("%s: the 202 answer %s of %s is not the listener's bytes of a KeptSendResponse or a PublishResponse", script, answer.BodyFile, name)
				}
			}
		}
	}
	if found == 0 {
		t.Fatal("no script answers 202 with an event_id: UNKNOWN")
	}
}

func scriptFiles(t *testing.T, script string) map[string][]byte {
	t.Helper()
	data, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	name := ""
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(line, "-- "); ok && strings.HasSuffix(strings.TrimSpace(rest), " --") {
			name = strings.TrimSuffix(strings.TrimSpace(rest), " --")
			continue
		}
		if name != "" {
			files[name] = append(files[name], line...)
		}
	}
	return files
}

func listenerBytes[T any](body []byte) bool {
	var value T
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&value) != nil {
		return false
	}
	again, err := json.Marshal(value)
	return err == nil && bytes.Equal(again, body)
}
