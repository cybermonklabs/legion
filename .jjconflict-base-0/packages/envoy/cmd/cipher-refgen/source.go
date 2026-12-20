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

// envoyModule is the Go module broker-refgen and the broker belong to and envoyDir where it sits in
// the repository, so an import of one of its packages maps to a directory broker-refgen can parse.
const (
	envoyModule = "github.com/sjawhar/envoy"
	envoyDir    = "packages/envoy"
)

// source is one Go package's non-test files that a release build compiles, parsed with their
// comments.
type source struct {
	root  string // the repository root
	dir   string // the package's directory, relative to root
	fset  *token.FileSet
	files []*ast.File
}

// releasePlatforms are the platforms the broker and agent-secrets are released for.
var releasePlatforms = [][2]string{
	{"darwin", "amd64"}, {"darwin", "arm64"},
	{"linux", "amd64"}, {"linux", "arm64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

// releaseBuilt reports whether a plain build (no tags of its own, no cgo) for one of
// releasePlatforms compiles the Go file name of dir, by its //go:build line and file name
// (go/build's MatchFile). A file only a build with a tag of its own compiles, as the exec tests'
// hooked build of agent-secrets (cmd/cipher/backoff_test_hook.go) is, is no part of the released
// program refgen documents.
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

// at is n's position as "dir/file.go:line", relative to the repository root.
func (s *source) at(n ast.Node) string {
	p := s.fset.Position(n.Pos())
	rel, err := filepath.Rel(s.root, p.Filename)
	if err != nil {
		rel = p.Filename
	}
	return fmt.Sprintf("%s:%d", filepath.ToSlash(rel), p.Line)
}

func (s *source) line(pos token.Pos) int { return s.fset.Position(pos).Line }

// fileOf is the file that holds n.
func (s *source) fileOf(n ast.Node) *ast.File {
	for _, f := range s.files {
		if f.Pos() <= n.Pos() && n.End() <= f.End() {
			return f
		}
	}
	return nil
}

// funcTable is every top-level function and method of one package that has a body, keyed by
// name; a method is keyed by its name alone, since refgen runs no type checker and resolves a call
// by the name it calls. A name more than one declaration shares, such as UnmarshalJSON declared on
// two body types, or a function and a method of one name, is ambiguous: the table keeps every
// declaration of it, and decl refuses it, naming each. So a package may declare a name refgen never
// resolves more than once, and every call and route row refgen does resolve by name reaches the
// one declaration of that name, never whichever of several came first.
type funcTable struct {
	src   *source
	decls map[string][]*ast.FuncDecl
}

// funcs is the package's funcTable.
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

// declares reports whether the package declares name, once or more.
func (t funcTable) declares(name string) bool { return len(t.decls[name]) > 0 }

// declaresMethod reports whether one of the package's declarations of name is a method.
func (t funcTable) declaresMethod(name string) bool {
	return slices.ContainsFunc(t.decls[name], func(fn *ast.FuncDecl) bool { return fn.Recv != nil })
}

// decl is the package's one declaration of name, nil when it declares none, and an error naming
// each declaration when more than one shares the name, which a caller refuses with the position
// of the call or the route row that named it.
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

// specs yields every spec of the package's declarations of the given kinds (token.TYPE,
// token.CONST, token.VAR), each with the declaration holding it, whose doc comment a lone spec's
// is.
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

// typeSpec finds a named type declared in the package and the declaration holding it.
func (s *source) typeSpec(name string) (*ast.TypeSpec, *ast.GenDecl) {
	for spec, gd := range s.specs(token.TYPE) {
		if ts := spec.(*ast.TypeSpec); ts.Name.Name == name {
			return ts, gd
		}
	}
	return nil, nil
}

// valueSpec finds a package-level var or const, and which of the spec's names it is.
func (s *source) valueSpec(name string) (*ast.ValueSpec, int) {
	for spec := range s.specs(token.VAR, token.CONST) {
		vs := spec.(*ast.ValueSpec)
		if i := slices.IndexFunc(vs.Names, func(n *ast.Ident) bool { return n.Name == name }); i >= 0 {
			return vs, i
		}
	}
	return nil, 0
}

// stringConst is the string a package-level const or var is set to: a literal, an
// errors.New(literal), or an fmt.Errorf(literal) with its verbs shown as "…".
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

// formatVerbs matches the fmt verbs a rendered message shows as "…".
var formatVerbs = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)

func strLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// constOf is the string an expression naming another package's constant, pkg.Name, is set to, as
// that package declares it; it answers false for anything else.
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

// stringValue is the string an expression spells: a string literal, a string constant of src, or
// another of the broker's packages' string constant (pkg.Name). It answers false for anything
// else.
func stringValue(src *source, file *ast.File, e ast.Expr) (string, bool) {
	if s, ok := strLit(e); ok {
		return s, true
	}
	if id, ok := e.(*ast.Ident); ok {
		return src.stringConst(id.Name)
	}
	return constOf(src, file, e)
}

// qualifiedType is a type expression of another package as pkg.Type, a pointer to one included,
// and "" for any other type expression.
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

// prose is a doc comment as one paragraph.
func prose(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.Join(strings.Fields(cg.Text()), " ")
}

// docOf is a declaration's doc comment as one paragraph, or, when it has none, fallback's: the
// comment at the end of its line, or the doc comment of the declaration group holding it.
func docOf(doc, fallback *ast.CommentGroup) string {
	if text := prose(doc); text != "" {
		return text
	}
	return prose(fallback)
}

// commentAbove is the text of a // comment that sits alone on the line just above line.
func (s *source) commentAbove(f *ast.File, line int) string {
	for _, cg := range f.Comments {
		if s.line(cg.End()) == line-1 {
			return prose(cg)
		}
	}
	return ""
}

// importDir maps the package an identifier names in file f to the repository directory it
// lives in, when it is one of the broker's own packages.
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

// httpStatus maps a net/http status constant's name to its code, from the names http.StatusText
// gives each code, and renamed's for the three constants not named after their text. A name it
// does not hold is a status refgen cannot read, and its readers refuse it.
var httpStatus = func() map[string]int {
	renamed := map[int]string{
		http.StatusNonAuthoritativeInfo: "StatusNonAuthoritativeInfo", // "Non-Authoritative Information"
		http.StatusProxyAuthRequired:    "StatusProxyAuthRequired",    // "Proxy Authentication Required"
		http.StatusTeapot:               "StatusTeapot",               // "I'm a teapot"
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
