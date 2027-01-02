package specgraph

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

type GoCode struct {
	Dir   string
	Env   []string
	found map[string]pkgTests
}

type pkgTests struct {
	count    map[string]int
	excluded map[string]string
	err      error
}

type ExcludedTestError struct {
	Name, File string
}

func (e *ExcludedTestError) Error() string {
	return fmt.Sprintf("specgraph: a build constraint leaves out %s, which declares %s", e.File, e.Name)
}

func (g *GoCode) Find(t Test) (int, error) {
	if t.Runner != "go" {
		return 0, fmt.Errorf("%w: runner %q", ErrSelector, t.Runner)
	}
	path, name, err := ParseSelector(t.Selector)
	if err != nil {
		return 0, err
	}
	p, asked := g.found[path]
	if !asked {
		p = g.tests(path)
		if g.found == nil {
			g.found = map[string]pkgTests{}
		}
		g.found[path] = p
	}
	if file, excluded := p.excluded[name]; excluded && p.count[name] == 0 {
		return 0, &ExcludedTestError{Name: name, File: file}
	}
	return p.count[name], p.err
}

func (g *GoCode) tests(path string) pkgTests {
	cmd := exec.Command("go", "list", "-json=Dir,TestGoFiles,XTestGoFiles,IgnoredGoFiles", "--", path)
	cmd.Dir = g.Dir
	cmd.Env = append(cmd.Environ(), g.Env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return pkgTests{err: fmt.Errorf("specgraph: go list %s in %s: %w: %s", path, g.Dir, err, strings.Join(strings.Fields(stderr.String()), " "))}
	}
	type listed struct {
		Dir                                       string
		TestGoFiles, XTestGoFiles, IgnoredGoFiles []string
	}
	var pkgs []listed
	for decoder := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listed
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return pkgTests{err: fmt.Errorf("specgraph: go list %s in %s: %w", path, g.Dir, err)}
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) != 1 {
		return pkgTests{err: fmt.Errorf("specgraph: go list %s in %s listed %d packages, not one", path, g.Dir, len(pkgs))}
	}
	fset := token.NewFileSet()
	declared := func(file string) ([]string, error) {
		parsed, err := parser.ParseFile(fset, filepath.Join(pkgs[0].Dir, file), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("specgraph: the tests of %s: %w", path, err)
		}
		var names []string
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && goTestSignature(fn) {
				names = append(names, fn.Name.Name)
			}
		}
		return names, nil
	}
	p := pkgTests{count: map[string]int{}, excluded: map[string]string{}}
	for _, file := range append(pkgs[0].TestGoFiles, pkgs[0].XTestGoFiles...) {
		names, err := declared(file)
		if err != nil {
			return pkgTests{err: err}
		}
		for _, name := range names {
			p.count[name]++
		}
	}
	for _, file := range pkgs[0].IgnoredGoFiles {
		if !strings.HasSuffix(file, "_test.go") {
			continue
		}
		names, err := declared(file)
		if err != nil {
			continue
		}
		for _, name := range names {
			if _, held := p.excluded[name]; !held {
				p.excluded[name] = filepath.Join(pkgs[0].Dir, file)
			}
		}
	}
	return p
}

func goTestSignature(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if (fn.Type.Results != nil && len(fn.Type.Results.List) > 0) || len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	pointer, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch typ := pointer.X.(type) {
	case *ast.Ident:
		return typ.Name == "T"
	case *ast.SelectorExpr:
		return typ.Sel.Name == "T"
	}
	return false
}
