package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const (
	agentGentypePkg = "k8s.io/client-go/gentype"
	agentRemotePkg  = "k8s.io/client-go/tools/remotecommand"
	agentExecAPI    = "a remote command executor (remotecommand.Executor)"
)

type agentSourceFile struct {
	file    *ast.File
	fset    *token.FileSet
	where   string
	imports map[string]string
}

func (f agentSourceFile) importOf(x ast.Expr) string {
	if id, ok := x.(*ast.Ident); ok {
		return f.imports[id.Name]
	}
	return ""
}

var (
	agentSources       = map[string][]agentSourceFile{}
	agentTypesPackages = map[*ssa.Program]map[string]*types.Package{}
)

func agentTypesPackageOf(prog *ssa.Program, importPath string) *types.Package {
	return agentAllTypesPackages(prog)[importPath]
}

func agentAllTypesPackages(prog *ssa.Program) map[string]*types.Package {
	all, ok := agentTypesPackages[prog]
	if !ok {
		all = map[string]*types.Package{}
		var visit func(p *types.Package)
		visit = func(p *types.Package) {
			if p == nil || all[p.Path()] != nil {
				return
			}
			all[p.Path()] = p
			for _, im := range p.Imports() {
				visit(im)
			}
		}
		for _, p := range prog.AllPackages() {
			visit(p.Pkg)
		}
		agentTypesPackages[prog] = all
	}
	return all
}

func agentPackageDir(pkg *types.Package, fset *token.FileSet) string {
	for _, name := range pkg.Scope().Names() {
		if p := pkg.Scope().Lookup(name).Pos(); p.IsValid() {
			if f := fset.File(p); f != nil {
				if dir := filepath.Dir(f.Name()); dir != "." {
					return dir
				}
			}
		}
	}
	return ""
}

func agentPackageFiles(pkg *types.Package, fset *token.FileSet, prog *ssa.Program) []agentSourceFile {
	return agentDirFiles(agentPackageDir(pkg, fset), pkg.Path(), pkg.Name(), prog)
}

func agentDirFiles(dir, pkgPath, pkgName string, prog *ssa.Program) []agentSourceFile {
	if dir == "" {
		return nil
	}
	if fs, ok := agentSources[dir]; ok {
		return fs
	}
	agentSources[dir] = nil
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []agentSourceFile
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		fs := token.NewFileSet()
		file, err := parser.ParseFile(fs, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil || file.Name.Name != pkgName {
			continue
		}
		sf := agentSourceFile{file: file, fset: fs, where: pkgPath + "/" + e.Name(), imports: map[string]string{}}
		for _, im := range file.Imports {
			p, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				continue
			}
			name := path.Base(p)
			if im.Name != nil {
				name = im.Name.Name
			} else if tp := agentTypesPackageOf(prog, p); tp != nil {
				name = tp.Name()
			}
			sf.imports[name] = p
		}
		out = append(out, sf)
	}
	agentSources[dir] = out
	return out
}

func agentLiteral(x ast.Expr) (string, bool) {
	lit, ok := x.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

type agentTypedResource struct {
	kind  string
	where string
}

func (w *world) agentTypedResources() map[string]agentTypedResource {
	k := w.kubeIndex()
	if k.resources != nil {
		return k.resources
	}
	k.resources = map[string]agentTypedResource{}
	prog := w.agentIndex().funcs[0].Prog
	for importPath, pkg := range agentAllTypesPackages(prog) {
		if !strings.HasPrefix(importPath, typedPrefix) {
			continue
		}
		for _, f := range agentPackageFiles(pkg, w.fset, prog) {
			ast.Inspect(f.file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				var fun ast.Expr
				var targs []ast.Expr
				switch x := call.Fun.(type) {
				case *ast.IndexListExpr:
					fun, targs = x.X, x.Indices
				case *ast.IndexExpr:
					fun, targs = x.X, []ast.Expr{x.Index}
				default:
					return true
				}
				sel, ok := fun.(*ast.SelectorExpr)
				if !ok || !strings.HasPrefix(sel.Sel.Name, "NewClient") || f.importOf(sel.X) != agentGentypePkg {
					return true
				}
				resource, ok := agentLiteral(call.Args[0])
				if !ok {
					return true
				}
				t := targs[0]
				if s, ok := t.(*ast.StarExpr); ok {
					t = s.X
				}
				ts, ok := t.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				api := agentTypesPackageOf(prog, f.importOf(ts.X))
				if api == nil {
					return true
				}
				gv := apiGroupVersion(api, w.fset)
				k.resources[gv+" "+resource] = agentTypedResource{kind: ts.Sel.Name, where: fmt.Sprintf("%s:%d", f.where, f.fset.Position(call.Pos()).Line)}
				return true
			})
		}
	}
	return k.resources
}

func (w *world) agentResourceOf(gv, kind string) string {
	found := ""
	for key, tr := range w.agentTypedResources() {
		g, resource, _ := strings.Cut(key, " ")
		if g == gv && tr.kind == kind {
			if found != "" && found != resource {
				return ""
			}
			found = resource
		}
	}
	return found
}

type agentKubeShape struct {
	verb, role, resource, sub string
	where                     string
}

func (w *world) agentTypedRequest(pkgPath, method string) (agentKubeShape, bool) {
	prog := w.agentIndex().funcs[0].Prog
	pkg := agentTypesPackageOf(prog, pkgPath)
	if pkg == nil {
		return agentKubeShape{}, false
	}
	dir := agentPackageDir(pkg, w.fset)
	rel := strings.TrimPrefix(pkgPath, "k8s.io/client-go/")
	var gentype []agentSourceFile
	if root, ok := strings.CutSuffix(dir, string(filepath.Separator)+filepath.FromSlash(rel)); ok && rel != pkgPath {
		gentype = agentDirFiles(filepath.Join(root, "gentype"), agentGentypePkg, "gentype", prog)
	}
	var shapes []agentKubeShape
	for _, files := range [][]agentSourceFile{agentPackageFiles(pkg, w.fset, prog), gentype} {
		for _, f := range files {
			for _, d := range f.file.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv == nil || fd.Name.Name != method || fd.Body == nil {
					continue
				}
				s := agentKubeShape{where: fmt.Sprintf("%s:%d", f.where, f.fset.Position(fd.Pos()).Line)}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					switch name := sel.Sel.Name; {
					case name == "Resource" && len(call.Args) == 1:
						if v, ok := agentLiteral(call.Args[0]); ok {
							s.resource = v
						}
					case name == "SubResource" && len(call.Args) > 0:
						var parts []string
						for _, a := range call.Args {
							v, ok := agentLiteral(a)
							if !ok {
								return true
							}
							parts = append(parts, v)
						}
						s.sub = strings.Join(parts, "/")
					case restVerbs[name] != "" && (len(call.Args) == 0 || name == "Patch" && len(call.Args) == 1):
						s.verb, s.role = name, restVerbs[name]
					}
					return true
				})
				if s.role != "" {
					shapes = append(shapes, s)
				}
			}
		}
		if len(shapes) > 0 {
			break
		}
	}
	if len(shapes) == 0 {
		return agentKubeShape{}, false
	}
	for _, s := range shapes[1:] {
		if s.verb != shapes[0].verb || s.sub != shapes[0].sub || s.resource != shapes[0].resource {
			return agentKubeShape{}, false
		}
	}
	return shapes[0], true
}

func agentBuildsRequest(t types.Type) bool {
	n := namedOf(t)
	return n != nil && namedPkg(t) == restPkg && (n.Obj().Name() == "Request" || n.Obj().Name() == "ResponseWrapper")
}

func (r *reader) agentTypedRequestTargets(recv vb, recvType types.Type, method string, consumed *[]*hole, depth int) []kubeTarget {
	shape, ok := r.w.agentTypedRequest(namedPkg(recvType), method)
	if !ok {
		return []kubeTarget{{open: "the request that the typed client's " + method + " builds is not read from its source"}}
	}
	gv, kind := typedKind(recvType, r.w.fset)
	what := shape.resource
	if shape.sub != "" {
		what += "/" + shape.sub
	}
	var out []kubeTarget
	for _, t := range r.clientTargets(recv, consumed, depth+1) {
		t.gv, t.kind, t.resource, t.sub, t.role, t.open = gv, kind, shape.resource, shape.sub, shape.role, ""
		t.how = append([]string{fmt.Sprintf("the typed client's %s builds a %s request for %s (%s)", method, strings.ToUpper(shape.verb), what, shape.where)}, t.how...)
		out = append(out, t)
	}
	return out
}

func (r *reader) agentCallSubresource(call ssa.CallInstruction, e *env, kc kubeCall) (string, string) {
	if kc.typed != nil {
		if shape, ok := r.w.agentTypedRequest(namedPkg(kc.typed), kc.verb); ok && shape.sub != "" {
			return shape.sub, fmt.Sprintf("subresource %s from the source of %s (%s)", shape.sub, kc.verb, shape.where)
		}
	}
	c := call.Common()
	sig := c.Signature()
	if sig == nil || !sig.Variadic() || sig.Params().Len() == 0 || sig.Params().At(sig.Params().Len()-1).Name() != "subresources" || len(c.Args) == 0 {
		return "", ""
	}
	last := c.Args[len(c.Args)-1]
	if k, ok := peel(last).(*ssa.Const); ok && k.Value == nil {
		return "", ""
	}
	var parts []string
	for _, ws := range r.list(vb{last, e}) {
		var words []string
		for _, w := range ws {
			s, ok := w.word.constant()
			if w.spread != nil || !ok {
				return "", ""
			}
			words = append(words, s)
		}
		if len(parts) > 0 && strings.Join(words, "/") != parts[0] {
			return "", ""
		}
		parts = []string{strings.Join(words, "/")}
	}
	if len(parts) == 0 || parts[0] == "" {
		return "", ""
	}
	return parts[0], "subresource " + parts[0] + " from the call's subresources argument"
}

func (r *reader) agentKubeFlow(b vb, what string, next func(vb) []kubeTarget) []kubeTarget {
	leave, ok := r.enter(b)
	if !ok {
		return []kubeTarget{{open: "the " + what + " depends on itself, or is past the reading budget"}}
	}
	defer leave()
	from, why, ok := r.flow(b)
	if !ok || len(from) == 0 {
		if why == "" {
			why = fmt.Sprintf("a run-time %s", strings.TrimPrefix(fmt.Sprintf("%T", b.v), "*ssa."))
		}
		return []kubeTarget{{open: "the " + what + " is " + why}}
	}
	var out []kubeTarget
	for _, f := range from {
		out = append(out, next(f)...)
	}
	return out
}

func agentCallOf(v ssa.Value) *ssa.Call {
	switch v := v.(type) {
	case *ssa.Call:
		return v
	case *ssa.Extract:
		if c, ok := v.Tuple.(*ssa.Call); ok && v.Index == 0 {
			return c
		}
	}
	return nil
}

func (r *reader) agentExecTargets(b vb, consumed *[]*hole, depth int) []kubeTarget {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.agentExecTargets(x, consumed, depth)
	}
	if p, ok := v.(*ssa.Parameter); ok && p.Parent() == r.root {
		*consumed = append(*consumed, &hole{what: "parameter " + p.Name(), param: p})
		return []kubeTarget{{open: "the executor is parameter " + p.Name() + " of " + shortFunc(p.Parent())}}
	}
	if depth > 24 {
		return []kubeTarget{{open: "the executor comes from too far away"}}
	}
	if call := agentCallOf(v); call != nil {
		callee := call.Common().StaticCallee()
		if callee != nil && callee.Pkg != nil && callee.Pkg.Pkg.Path() == agentRemotePkg && callee.Signature.Recv() == nil {
			args := call.Common().Args
			if callee.Name() == "NewFallbackExecutor" && len(args) >= 2 {
				return agentMergeFallback(r.agentExecTargets(vb{args[0], b.e}, consumed, depth+1), r.agentExecTargets(vb{args[1], b.e}, consumed, depth+1))
			}
			params := callee.Signature.Params()
			method := ""
			for i := range params.Len() {
				if params.At(i).Name() == "method" && i < len(args) {
					method = r.agentExecMethod(callee.Name(), vb{args[i], b.e})
				}
			}
			for i := range params.Len() {
				if params.At(i).Name() != "url" || i >= len(args) {
					continue
				}
				connects := fmt.Sprintf("%s to that URL, which remotecommand.%s (%s) makes", method, callee.Name(), r.agentWhere(call.Parent(), call.Pos()))
				var out []kubeTarget
				for _, t := range r.agentURLTargets(vb{args[i], b.e}, consumed, depth+1) {
					t.how = append(t.how, connects)
					out = append(out, t)
				}
				return out
			}
			return []kubeTarget{{open: "remotecommand." + callee.Name() + " takes no url the lane reads"}}
		}
	}
	return r.agentKubeFlow(vb{v, b.e}, "executor", func(f vb) []kubeTarget { return r.agentExecTargets(f, consumed, depth+1) })
}

func (r *reader) agentExecMethod(constructor string, method vb) string {
	protocol := "an SPDY"
	if strings.Contains(constructor, "WebSocket") {
		protocol = "a WebSocket"
	}
	var methods []string
	for _, p := range r.str(method) {
		methods = append(methods, agentPhraseText(p))
	}
	return protocol + " " + strings.Join(methods, " or ")
}

func (r *reader) agentURLTargets(b vb, consumed *[]*hole, depth int) []kubeTarget {
	v := peel(b.v)
	if x, ok := b.e.lookup(v); ok {
		return r.agentURLTargets(x, consumed, depth)
	}
	if p, ok := v.(*ssa.Parameter); ok && p.Parent() == r.root {
		*consumed = append(*consumed, &hole{what: "parameter " + p.Name(), param: p})
		return []kubeTarget{{open: "the URL is parameter " + p.Name() + " of " + shortFunc(p.Parent())}}
	}
	if depth > 24 {
		return []kubeTarget{{open: "the URL comes from too far away"}}
	}
	if call := agentCallOf(v); call != nil {
		c := call.Common()
		if callee := c.StaticCallee(); callee != nil && callee.Signature.Recv() != nil && len(c.Args) == 1 {
			recvType := callee.Signature.Recv().Type()
			if n := namedOf(recvType); n != nil {
				switch {
				case callee.Name() == "URL" && namedPkg(recvType) == restPkg && n.Obj().Name() == "Request":
					var out []kubeTarget
					for _, t := range r.restTargets(vb{c.Args[0], b.e}, consumed, depth+1) {
						t.how = slices.Clone(t.how)
						if i := slices.Index(t.how, agentStartedWords(t.builder)); i >= 0 {
							t.how[i] = "built with the REST client's " + t.builder + "(), whose method the executor does not send"
						}
						t.how = append(t.how, "the URL of the REST request")
						out = append(out, t)
					}
					return out
				case callee.Name() == "String" && namedPkg(recvType) == "net/url" && n.Obj().Name() == "URL":
					return r.agentURLTargets(vb{c.Args[0], b.e}, consumed, depth+1)
				}
			}
		}
	}
	return r.agentKubeFlow(vb{v, b.e}, "URL", func(f vb) []kubeTarget { return r.agentURLTargets(f, consumed, depth+1) })
}

func agentMergeFallback(primary, fallback []kubeTarget) []kubeTarget {
	key := func(t kubeTarget) (string, string) {
		last := ""
		how := t.how
		if len(how) > 0 {
			last, how = how[len(how)-1], how[:len(how)-1]
		}
		var spaces []string
		for _, p := range t.namespace {
			if s, ok := p.constant(); ok {
				spaces = append(spaces, s)
			} else {
				spaces = append(spaces, programHole(p))
			}
		}
		return strings.Join([]string{t.name(), t.role, t.open, strings.Join(how, "; "), strings.Join(spaces, ",")}, "|"), last
	}
	out := slices.Clone(primary)
	for _, f := range fallback {
		fk, flast := key(f)
		merged := false
		for i := range out {
			ok, olast := key(out[i])
			if ok != fk || len(out[i].how) == 0 {
				continue
			}
			out[i].how = append(slices.Clone(out[i].how[:len(out[i].how)-1]), "the first connection is "+olast+"; the fallback is "+flast)
			merged = true
			break
		}
		if !merged {
			out = append(out, f)
		}
	}
	return out
}
