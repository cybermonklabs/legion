package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIProductionHasNoBareGoroutines(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no API source files found")
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		violations, err := bareAPIGoroutines(path, nil)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			continue
		}
		for _, violation := range violations {
			t.Error(violation)
		}
	}
}

func TestAPIGoroutineCensusSyntaxControls(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		body string
		want string
	}{
		{name: "named call", body: "go f()", want: "planted.go:2: planted contains a bare go statement"},
		{name: "function literal", body: "go func() {}()", want: "planted.go:2: planted contains a bare go statement"},
		{name: "method named Go", body: "go owner.Go(f)", want: "planted.go:2: planted contains a bare go statement"},
		{name: "plain call", body: "f()"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			violations, err := bareAPIGoroutines("planted.go", "package api\nfunc planted() { "+tt.body+" }\n")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(violations, "\n"); got != tt.want {
				t.Fatalf("census = %q, want %q", got, tt.want)
			}
		})
	}
}

func bareAPIGoroutines(path string, source any) ([]string, error) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, source, 0)
	if err != nil {
		return nil, err
	}
	var violations []string
	ast.Inspect(file, func(node ast.Node) bool {
		launch, ok := node.(*ast.GoStmt)
		if !ok {
			return true
		}
		function := "package initializer"
		for _, declaration := range file.Decls {
			if declared, ok := declaration.(*ast.FuncDecl); ok && declared.Pos() <= launch.Pos() && launch.End() <= declared.End() {
				function = declared.Name.Name
				break
			}
		}
		position := positions.Position(launch.Pos())
		violations = append(violations, fmt.Sprintf("%s:%d: %s contains a bare go statement", position.Filename, position.Line, function))
		return true
	})
	return violations, nil
}
