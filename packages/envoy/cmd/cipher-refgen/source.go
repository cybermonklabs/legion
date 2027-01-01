package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	envoyModule = "github.com/cybermonklabs/legion/packages/envoy"
	envoyDir    = "packages/envoy"
)

type source struct {
	root  string
	dir   string
	fset  *token.FileSet
	files []*ast.File
}

var releasePlatforms = [][2]string{
	{"darwin", "amd64"}, {"darwin", "arm64"},
	{"linux", "amd64"}, {"linux", "arm64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

func releaseBuilt(dir, name string) (bool, error) {
	for _, platform := range releasePlatforms {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled, ctx.BuildTags = platform[0], platform[1], false, nil
		if ok, err := ctx.MatchFile(dir, name); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func parseDir(root, dir string) (*source, error) {
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return nil, err
	}
	s := &source{root: root, dir: dir, fset: token.NewFileSet()}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if built, err := releaseBuilt(filepath.Join(root, dir), name); err != nil {
			return nil, err
		} else if !built {
			continue
		}
		f, err := parser.ParseFile(s.fset, filepath.Join(root, dir, name), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		s.files = append(s.files, f)
	}
	if len(s.files) == 0 {
		return nil, fmt.Errorf("%s has no Go files", dir)
	}
	return s, nil
}

func (s *source) at(n ast.Node) string {
	p := s.fset.Position(n.Pos())
	rel, err := filepath.Rel(s.root, p.Filename)
	if err != nil {
		rel = p.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(rel), p.Line)
}

func (s *source) line(pos token.Pos) int { return s.fset.Position(pos).Line }

func (s *source) fileOf(n ast.Node) *ast.File {
	for _, f := range s.files {
		if f.Pos() <= n.Pos() && n.End() <= f.End() {
			return f
		}
	}
	return nil
}

type funcTable struct {
	src   *source
	decls map[string][]*ast.FuncDecl
}

func (s *source) funcs() funcTable {
	t := funcTable{src: s, decls: map[string][]*ast.FuncDecl{}}
	for _, f := range s.files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				t.decls[fn.Name.Name] = append(t.decls[fn.Name.Name], fn)
			}
		}
	}
	return t
}

func (t funcTable) declares(name string) bool { return len(t.decls[name]) > 0 }

func (t funcTable) declaresMethod(name string) bool {
	return slices.ContainsFunc(t.decls[name], func(fn *ast.FuncDecl) bool { return fn.Recv != nil })
}

func (t funcTable) decl(name string) (*ast.FuncDecl, error) {
	decls := t.decls[name]
	switch len(decls) {
	case 0:
		return nil, nil
	case 1:
		return decls[0], nil
	}
	at := make([]string, len(decls))
	for i, fn := range decls {
		at[i] = t.src.at(fn)
	}
	return nil, fmt.Errorf("%s each declare %s, and refgen resolves a call by its name alone, so it cannot tell which one this reaches", strings.Join(at, " and "), name)
}

func (s *source) specs(toks ...token.Token) iter.Seq2[ast.Spec, *ast.GenDecl] {
	return func(yield func(ast.Spec, *ast.GenDecl) bool) {
		for _, f := range s.files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || !slices.Contains(toks, gd.Tok) {
					continue
				}
				for _, spec := range gd.Specs {
					if !yield(spec, gd) {
						return
					}
				}
			}
		}
	}
}

func (s *source) typeSpec(name string) (*ast.TypeSpec, *ast.GenDecl) {
	for spec, gd := range s.specs(token.TYPE) {
		if ts := spec.(*ast.TypeSpec); ts.Name.Name == name {
			return ts, gd
		}
	}
	return nil, nil
}

func (s *source) valueSpec(name string) (*ast.ValueSpec, int) {
	for spec := range s.specs(token.VAR, token.CONST) {
		vs := spec.(*ast.ValueSpec)
		if i := slices.IndexFunc(vs.Names, func(n *ast.Ident) bool { return n.Name == name }); i >= 0 {
			return vs, i
		}
	}
	return nil, 0
}

func (s *source) stringConst(name string) (string, bool) {
	vs, i := s.valueSpec(name)
	if vs == nil || i >= len(vs.Values) {
		return "", false
	}
	switch v := vs.Values[i].(type) {
	case *ast.BasicLit:
		return strLit(v)
	case *ast.CallExpr:
		sel, ok := v.Fun.(*ast.SelectorExpr)
		if !ok || len(v.Args) == 0 {
			return "", false
		}
		pkg, _ := sel.X.(*ast.Ident)
		if pkg == nil {
			return "", false
		}
		text, ok := strLit(v.Args[0])
		switch {
		case !ok:
			return "", false
		case pkg.Name == "errors" && sel.Sel.Name == "New":
			return text, true
		case pkg.Name == "fmt" && sel.Sel.Name == "Errorf":
			return formatVerbs.ReplaceAllString(text, "…"), true
		}
	}
	return "", false
}

var formatVerbs = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)

func strLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func (s *source) routePattern(e ast.Expr, visiting map[string]bool) (string, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		if visiting[x.Name] {
			return "", false
		}
		for spec := range s.specs(token.CONST) {
			vs := spec.(*ast.ValueSpec)
			if x.Obj != nil && x.Obj.Decl != vs {
				continue
			}
			for i, name := range vs.Names {
				if name.Name == x.Name && i < len(vs.Values) {
					visiting[x.Name] = true
					pattern, ok := s.routePattern(vs.Values[i], visiting)
					delete(visiting, x.Name)
					return pattern, ok
				}
			}
		}
		return "", false
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		left, leftOK := s.routePattern(x.X, visiting)
		right, rightOK := s.routePattern(x.Y, visiting)
		return left + right, leftOK && rightOK
	case *ast.ParenExpr:
		return s.routePattern(x.X, visiting)
	default:
		return strLit(e)
	}
}

func constOf(src *source, file *ast.File, e ast.Expr) (string, bool) {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	dir, ok := importDir(file, pkg.Name)
	if !ok {
		return "", false
	}
	other, err := parseDir(src.root, dir)
	if err != nil {
		return "", false
	}
	return other.stringConst(sel.Sel.Name)
}

func stringValue(src *source, file *ast.File, e ast.Expr) (string, bool) {
	if s, ok := strLit(e); ok {
		return s, true
	}
	if id, ok := e.(*ast.Ident); ok {
		return src.stringConst(id.Name)
	}
	return constOf(src, file, e)
}

func qualifiedType(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}

func intLit(e ast.Expr) (int, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	n, err := strconv.Atoi(lit.Value)
	return n, err == nil
}

func prose(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.Join(strings.Fields(cg.Text()), " ")
}

func docOf(doc, fallback *ast.CommentGroup) string {
	if text := prose(doc); text != "" {
		return text
	}
	return prose(fallback)
}

func (s *source) commentAbove(f *ast.File, line int) string {
	for _, cg := range f.Comments {
		if s.line(cg.End()) == line-1 {
			return prose(cg)
		}
	}
	return ""
}

func importDir(f *ast.File, ident string) (string, bool) {
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := filepath.Base(path)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name != ident {
			continue
		}
		rest, ok := strings.CutPrefix(path, envoyModule+"/")
		if !ok {
			return "", false
		}
		return envoyDir + "/" + rest, true
	}
	return "", false
}

var httpStatus = func() map[string]int {
	renamed := map[int]string{
		http.StatusNonAuthoritativeInfo: "StatusNonAuthoritativeInfo",
		http.StatusProxyAuthRequired:    "StatusProxyAuthRequired",
		http.StatusTeapot:               "StatusTeapot",
	}
	out := map[string]int{}
	for code := 100; code < 600; code++ {
		text := http.StatusText(code)
		if text == "" {
			continue
		}
		name := "Status" + strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, text)
		if n, ok := renamed[code]; ok {
			name = n
		}
		out[name] = code
	}
	return out
}()

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
