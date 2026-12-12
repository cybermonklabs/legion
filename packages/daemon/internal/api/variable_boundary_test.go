package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// serverVariableReferences reports package variables whose declared type or initializer names a
// server package. The later API split moves declarations that name those packages, but the move
// tool cannot move variables.
func serverVariableReferences(name string, src any) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil, err
	}
	server := map[string]bool{
		"store": true, "record": true, "supervise": true, "config": true, "intake": true,
		"pause": true, "controller": true, "appauth": true, "credential": true, "experiment": true,
		"treelifecycle": true, "omplaunch": true, "blockers": true,
	}
	aliases := make(map[string]bool)
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		base := filepath.Base(path)
		if !strings.HasPrefix(path, "github.com/jackc/pgx") && !(strings.HasPrefix(path, "github.com/sjawhar/legion/daemon/internal/") && server[base]) {
			continue
		}
		if imp.Name != nil {
			base = imp.Name.Name
			if base == "." {
				return nil, fmt.Errorf("%s: dot-imported server package %s cannot be checked", name, path)
			}
		}
		aliases[base] = true
	}
	var found []string
	for _, decl := range f.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.VAR {
			continue
		}
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			mentionsServer := false
			inspect := func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok {
					if id, ok := selector.X.(*ast.Ident); ok && aliases[id.Name] {
						mentionsServer = true
					}
				}
				return true
			}
			if value.Type != nil {
				ast.Inspect(value.Type, inspect)
			}
			for _, expr := range value.Values {
				ast.Inspect(expr, inspect)
			}
			if mentionsServer {
				for _, id := range value.Names {
					found = append(found, id.Name)
				}
			}
		}
	}
	return found, nil
}

func TestAPIVariablesDoNotNameServerPackages(t *testing.T) {
	t.Parallel()
	// The control uses both an aliased server type and a server-valued initializer, plus a
	// function and a variable from a non-server package that must not be reported.
	const control = `package fixture
import (r "github.com/sjawhar/legion/daemon/internal/record"; "strings")
var typed r.DesignStep
var initialized = r.DesignStepSpec
var allowed = strings.TrimSpace("x")
func allowedFunction() { _ = r.DesignStepSpec }
`
	got, err := serverVariableReferences("control.go", control)
	if err != nil || strings.Join(got, ",") != "typed,initialized" {
		t.Fatalf("variable control = %v, %v; want typed,initialized", got, err)
	}
	if _, err := serverVariableReferences("dot.go", `package fixture; import . "github.com/sjawhar/legion/daemon/internal/record"; var hidden DesignStep`); err == nil {
		t.Fatal("a dot-imported server type must not be reported as clean")
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("cannot enumerate API sources: %v (%d files)", err, len(files))
	}
	read := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if _, err := os.Stat(name); err != nil {
			t.Fatal(err)
		}
		read++
		references, err := serverVariableReferences(name, nil)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, variable := range references {
			t.Errorf("%s: package variable %s names a server package", name, variable)
		}
	}
	if read == 0 {
		t.Fatal("no API production sources were enumerated")
	}
}
