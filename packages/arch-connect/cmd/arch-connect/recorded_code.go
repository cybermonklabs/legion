package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

type recordedModule struct {
	Path string
	Dir  string
}

func recordedModules(root string) ([]recordedModule, error) {
	var out []recordedModule
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (d.Name() == "testdata" || d.Name() == "vendor" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mod := modfile.ModulePath(data)
		if mod == "" {
			return fmt.Errorf("%s names no module", path)
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		out = append(out, recordedModule{Path: mod, Dir: filepath.ToSlash(rel)})
		return nil
	})
	return out, err
}

func recordedModuleOf(mods []recordedModule, importPath string) (recordedModule, bool) {
	var best recordedModule
	for _, m := range mods {
		if (importPath == m.Path || strings.HasPrefix(importPath, m.Path+"/")) && len(m.Path) > len(best.Path) {
			best = m
		}
	}
	return best, best.Path != ""
}

func recordedRepoDir(m recordedModule, importPath string) string {
	return strings.TrimPrefix(m.Dir+strings.TrimPrefix(importPath, m.Path), "./")
}

type recordedSite struct {
	File   string
	Line   int
	Col    int
	Symbol string
	Via    string
}

func recordedIsSlog(fn *types.Func, name string) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "log/slog" && fn.Name() == name && fn.Signature().Recv() == nil
}

type recordedWanted struct {
	Exact    map[string]bool
	Prefixes []string
	Members  map[string]bool
}

func (w recordedWanted) keys(s string) []string {
	var out []string
	if w.Exact[s] {
		out = append(out, s)
	}
	for _, p := range w.Prefixes {
		if strings.HasPrefix(s, p) {
			out = append(out, p)
		}
	}
	return out
}

func recordedAnswerKey(member, value string) string {
	return "answer:" + member + "=" + value
}

type recordedScan struct {
	root   string
	wanted recordedWanted
	sites  map[string][]recordedSite
	stored map[string][]recordedStored
	reads  []recordedRead
}

type recordedStored struct {
	Keys []string
	At   string
}

type recordedRead struct {
	Var  string
	Expr string
	Site recordedSite
}

func recordedCodeSites(root string, mod recordedModule, mainPath string, wanted recordedWanted) (map[string][]recordedSite, error) {
	dir := filepath.Join(root, filepath.FromSlash(mod.Dir))
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	graph, err := packages.Load(&packages.Config{Dir: dir, Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps | packages.NeedModule, Env: env}, mainPath)
	if err != nil {
		return nil, err
	}
	if packages.PrintErrors(graph) != 0 || len(graph) != 1 || graph[0].Name != "main" {
		return nil, fmt.Errorf("%s is not one loadable main package", mainPath)
	}
	var own []string
	packages.Visit(graph, nil, func(p *packages.Package) {
		if p.Module == nil || p.Module.Dir == "" {
			return
		}
		if rel, err := filepath.Rel(root, p.Module.Dir); err == nil && filepath.IsLocal(rel) {
			own = append(own, p.PkgPath)
		}
	})
	slices.Sort(own)
	loaded, err := packages.Load(&packages.Config{Dir: dir, Mode: packages.LoadSyntax, Env: env}, own...)
	if err != nil {
		return nil, err
	}
	if packages.PrintErrors(loaded) != 0 {
		return nil, fmt.Errorf("could not type-check the packages %s links", mainPath)
	}
	s := &recordedScan{root: root, wanted: wanted, sites: map[string][]recordedSite{}, stored: map[string][]recordedStored{}}
	for _, p := range loaded {
		for _, f := range p.Syntax {
			s.file(p, f)
		}
	}
	for _, r := range s.reads {
		for _, st := range s.stored[r.Var] {
			for _, k := range st.Keys {
				site := r.Site
				site.Via += ": " + r.Expr + ", set to the message at " + st.At
				s.sites[k] = append(s.sites[k], site)
			}
		}
	}
	sites := s.sites
	for k := range sites {
		slices.SortFunc(sites[k], func(a, b recordedSite) int {
			return strings.Compare(fmt.Sprintf("%s:%09d:%09d:%s", a.File, a.Line, a.Col, a.Via), fmt.Sprintf("%s:%09d:%09d:%s", b.File, b.Line, b.Col, b.Via))
		})
		sites[k] = slices.Compact(sites[k])
	}
	return sites, nil
}

func recordedVarKey(info *types.Info, e ast.Expr) string {
	var id *ast.Ident
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		id = e
	case *ast.SelectorExpr:
		id = e.Sel
	default:
		return ""
	}
	obj := info.ObjectOf(id)
	v, ok := obj.(*types.Var)
	if !ok || v.Pkg() == nil {
		return ""
	}
	switch {
	case v.IsField():
		return v.Pkg().Path() + "#field:" + v.Name()
	case v.Parent() == v.Pkg().Scope():
		return v.Pkg().Path() + "." + v.Name()
	}
	return fmt.Sprintf("%s@%d", v.Pkg().Path(), v.Pos())
}

func recordedParts(e ast.Expr) []ast.Expr {
	if b, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && b.Op == token.ADD {
		return append(recordedParts(b.X), recordedParts(b.Y)...)
	}
	return []ast.Expr{ast.Unparen(e)}
}

func recordedJSONMember(t types.Type, field string) (string, bool) {
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return "", false
	}
	for i := range st.NumFields() {
		if st.Field(i).Name() != field {
			continue
		}
		if !st.Field(i).Exported() {
			return "", false
		}
		name, _, _ := strings.Cut(reflect.StructTag(st.Tag(i)).Get("json"), ",")
		if name == "-" {
			return "", false
		}
		if name == "" {
			if st.Field(i).Anonymous() {
				return "", false
			}
			name = field
		}
		return name, true
	}
	return "", false
}

func (s *recordedScan) file(p *packages.Package, f *ast.File) {
	fset, info := p.Fset, p.TypesInfo
	file, err := filepath.Rel(s.root, fset.File(f.Pos()).Name())
	if err != nil || !filepath.IsLocal(file) {
		return
	}
	file = filepath.ToSlash(file)
	qualifier := func(pkg *types.Package) string { return pkg.Name() }
	var stack []ast.Node
	site := func(e ast.Node, via string) recordedSite {
		pos := fset.PositionFor(e.Pos(), false)
		return recordedSite{File: file, Line: pos.Line, Col: pos.Column, Symbol: recordedEnclosing(stack, info, qualifier), Via: via}
	}
	constKeys := func(e ast.Expr) []string {
		tv, ok := info.Types[e]
		if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
			return nil
		}
		return s.wanted.keys(constant.StringVal(tv.Value))
	}
	valueKeys := func(e ast.Expr) []string {
		if keys := constKeys(e); keys != nil {
			return keys
		}
		var out []string
		for _, part := range recordedParts(e) {
			out = append(out, constKeys(part)...)
		}
		return out
	}
	store := func(lhs ast.Expr, rhs ast.Expr) {
		keys := valueKeys(rhs)
		if call, ok := rhs.(*ast.CallExpr); ok && len(call.Args) == 4 {
			if fn, _ := typeutil.Callee(info, call).(*types.Func); recordedIsSlog(fn, "NewRecord") {
				keys = valueKeys(call.Args[2])
			}
		}
		if len(keys) == 0 {
			return
		}
		if v := recordedVarKey(info, lhs); v != "" {
			pos := fset.PositionFor(rhs.Pos(), false)
			s.stored[v] = append(s.stored[v], recordedStored{Keys: keys, At: fmt.Sprintf("%s:%d", file, pos.Line)})
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.CallExpr:
			fn, _ := typeutil.Callee(info, n).(*types.Func)
			callee := types.ExprString(n.Fun)
			if fn != nil {
				callee = recordedFuncName(fn, qualifier)
			}
			if recordedIsSlog(fn, "NewRecord") {
				break
			}
			for _, a := range n.Args {
				via := "argument of " + callee
				if keys := constKeys(a); keys != nil {
					for _, k := range keys {
						s.sites[k] = append(s.sites[k], site(a, via))
					}
					continue
				}
				for _, part := range recordedParts(a) {
					for _, k := range constKeys(part) {
						s.sites[k] = append(s.sites[k], site(a, via+" (joined from parts)"))
					}
					if v := recordedVarKey(info, part); v != "" {
						s.reads = append(s.reads, recordedRead{Var: v, Expr: types.ExprString(part), Site: site(a, via)})
					}
				}
			}
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) {
				for i := range n.Rhs {
					store(n.Lhs[i], n.Rhs[i])
				}
			}
		case *ast.ValueSpec:
			for i, v := range n.Values {
				if i < len(n.Names) {
					store(n.Names[i], v)
				}
			}
		case *ast.CompositeLit:
			t := info.TypeOf(n)
			if t == nil || len(s.wanted.Members) == 0 {
				break
			}
			what := types.TypeString(t, qualifier) + " literal"
			for _, el := range n.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				var member string
				if id, isID := kv.Key.(*ast.Ident); isID {
					if _, isStruct := t.Underlying().(*types.Struct); isStruct {
						member, _ = recordedJSONMember(t, id.Name)
					}
				}
				if tv, ok := info.Types[kv.Key]; member == "" && ok && tv.Value != nil && tv.Value.Kind() == constant.String {
					if _, isMap := t.Underlying().(*types.Map); isMap {
						member = constant.StringVal(tv.Value)
					}
				}
				if !s.wanted.Members[member] {
					continue
				}
				via := fmt.Sprintf("writes the answer's %q member: %s in a %s", member, types.ExprString(kv.Key), what)
				at := site(kv, via)
				s.sites[recordedAnswerKey(member, "")] = append(s.sites[recordedAnswerKey(member, "")], at)
				if tv, ok := info.Types[kv.Value]; ok && tv.Value != nil {
					v := tv.Value.ExactString()
					if tv.Value.Kind() == constant.String {
						v = constant.StringVal(tv.Value)
					}
					s.sites[recordedAnswerKey(member, v)] = append(s.sites[recordedAnswerKey(member, v)], at)
				}
			}
		}
		return true
	})
}

func recordedFuncName(fn *types.Func, q types.Qualifier) string {
	sig, _ := fn.Type().(*types.Signature)
	if sig != nil && sig.Recv() != nil {
		return "(" + types.TypeString(sig.Recv().Type(), q) + ")." + fn.Name()
	}
	if fn.Pkg() != nil {
		return fn.Pkg().Name() + "." + fn.Name()
	}
	return fn.Name()
}

func recordedEnclosing(stack []ast.Node, info *types.Info, q types.Qualifier) string {
	literal := false
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.FuncLit:
			literal = true
		case *ast.FuncDecl:
			name := n.Name.Name
			if fn, ok := info.Defs[n.Name].(*types.Func); ok {
				name = recordedFuncName(fn, q)
			}
			if literal {
				return name + " (a function literal in it)"
			}
			return name
		}
	}
	return "package level"
}

func (s recordedSite) cite() recordedCite {
	return recordedCite{File: s.File, Line: s.Line, Col: s.Col, Symbol: s.Symbol + ": " + s.Via}
}
