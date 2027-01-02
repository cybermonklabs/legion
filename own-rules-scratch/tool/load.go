package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const base = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

type world struct {
	fset   *token.FileSet
	pkg    *types.Package
	info   *types.Info
	prod   []*ast.File
	tests  []*ast.File
	ext    []*ast.File
	extPkg *types.Package
	errs   []error
}

func tagOK(path string, tags map[string]bool) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "package ") {
			return true
		}
		if constraint.IsGoBuild(l) {
			x, err := constraint.Parse(l)
			if err != nil {
				panic(err)
			}
			return x.Eval(func(t string) bool { return tags[t] || t == "linux" || t == "amd64" || strings.HasPrefix(t, "go1") })
		}
	}
	return true
}

type imp struct {
	w      *world
	dir    string
	gc     types.Importer
	source map[string]bool
	done   map[string]*types.Package
	tags   map[string]bool
}

func (i *imp) Import(p string) (*types.Package, error) {
	if p == base && i.w.pkg != nil {
		return i.w.pkg, nil
	}
	if d, ok := i.done[p]; ok {
		return d, nil
	}
	if !strings.HasPrefix(p, base+"/") {
		return i.gc.Import(p)
	}
	sub := filepath.Join(i.dir, strings.TrimPrefix(p, base))
	files, _ := filepath.Glob(filepath.Join(sub, "*.go"))
	var as []*ast.File
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || !tagOK(f, i.tags) {
			continue
		}
		a, err := parser.ParseFile(i.w.fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		as = append(as, a)
	}
	conf := types.Config{Importer: i}
	pkg, err := conf.Check(p, i.w.fset, as, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	i.done[p] = pkg
	return pkg, nil
}

func load(dir, exp string, tagList []string) *world {
	w := &world{fset: token.NewFileSet()}
	tags := map[string]bool{}
	for _, t := range tagList {
		tags[t] = true
	}
	m := map[string]string{}
	source := map[string]bool{}
	b, err := os.ReadFile(exp)
	if err != nil {
		panic(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if i := strings.Index(l, " ["); i >= 0 {
			source[l[:i]] = true
			continue
		}
		if p, f, ok := strings.Cut(l, " "); ok && f != "" {
			m[p] = f
		}
	}
	delete(source, base)
	gc := importer.ForCompiler(w.fset, "gc", func(p string) (io.ReadCloser, error) {
		f, ok := m[p]
		if !ok {
			return nil, fmt.Errorf("no export %s", p)
		}
		return os.Open(f)
	})
	im := &imp{w: w, dir: dir, gc: gc, source: source, done: map[string]*types.Package{}, tags: tags}
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	sort.Strings(files)
	for _, f := range files {
		if !tagOK(f, tags) {
			continue
		}
		a, err := parser.ParseFile(w.fset, f, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			panic(err)
		}
		if strings.HasSuffix(a.Name.Name, "_test") {
			w.ext = append(w.ext, a)
			continue
		}
		if strings.HasSuffix(f, "_test.go") {
			w.tests = append(w.tests, a)
		} else {
			w.prod = append(w.prod, a)
		}
	}
	w.info = &types.Info{Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: im, Error: func(e error) { w.errs = append(w.errs, e) }}
	w.pkg = nil
	pkg := types.NewPackage(base, "pmdoc")
	c := types.NewChecker(&conf, w.fset, pkg, w.info)
	if err := c.Files(w.prod); err != nil {
		fmt.Fprintln(os.Stderr, "prod:", err)
	}
	w.pkg = pkg
	if err := c.Files(w.tests); err != nil {
		fmt.Fprintln(os.Stderr, "tests:", err)
	}
	if len(w.ext) > 0 {
		w.extPkg = types.NewPackage(base+"_test", "pmdoc_test")
		if err := types.NewChecker(&conf, w.fset, w.extPkg, w.info).Files(w.ext); err != nil {
			fmt.Fprintln(os.Stderr, "external tests:", err)
		}
	}
	return w
}
