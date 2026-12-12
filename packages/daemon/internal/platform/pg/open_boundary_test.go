package pg

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"golang.org/x/tools/go/packages"
)

// TestNoFileOutsidePlatformPgOpensAConnection reads the typed calls in production packages. It
// checks the driver function object, including the receiver type of pgxpool.Pool.Acquire, rather
// than spelling alone. A call inside this package is the control for a scan that loaded nothing.
func TestNoFileOutsidePlatformPgOpensAConnection(t *testing.T) {
	root := testcheckout.In(t, "../../..")
	loaded, err := packages.Load(&packages.Config{
		Dir: root,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo,
	}, "./...")
	if err != nil || len(loaded) == 0 {
		t.Fatalf("UNKNOWN: loading daemon packages: %v (packages %d)", err, len(loaded))
	}
	inside := 0
	for _, pkg := range loaded {
		if len(pkg.Errors) != 0 {
			t.Fatalf("UNKNOWN: loading %s: %v", pkg.PkgPath, pkg.Errors)
		}
		for i, file := range pkg.Syntax {
			name := pkg.CompiledGoFiles[i]
			rel, err := filepath.Rel(root, name)
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.ToSlash(rel)
			if strings.HasSuffix(rel, "_test.go") || strings.Contains("/"+rel, "/testdata/") {
				continue
			}
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				fn, ok := pkg.TypesInfo.Uses[selector.Sel].(*types.Func)
				if !ok || fn.Pkg() == nil || !opensConnection(fn) {
					return true
				}
				if strings.HasPrefix(rel, "internal/platform/pg/") {
					inside++
				} else if !strings.HasPrefix(rel, "internal/testpg/") {
					t.Errorf("connection opened outside platform/pg: %s:%d %s", rel, pkg.Fset.Position(call.Pos()).Line, fn.FullName())
				}
				return true
			})
		}
	}
	if inside == 0 {
		t.Fatal("UNKNOWN: the scan found no connection opener inside platform/pg")
	}
}

func opensConnection(fn *types.Func) bool {
	path, name := fn.Pkg().Path(), fn.Name()
	switch path {
	case "github.com/jackc/pgx/v5":
		return name == "Connect" || name == "ConnectConfig"
	case "github.com/jackc/pgx/v5/pgconn":
		return name == "Connect"
	case "github.com/jackc/pgx/v5/pgxpool":
		if name == "New" || name == "NewWithConfig" {
			return true
		}
		if name == "Acquire" {
			sig, ok := fn.Type().(*types.Signature)
			if !ok || sig.Recv() == nil {
				return false
			}
			return types.TypeString(sig.Recv().Type(), func(p *types.Package) string { return p.Path() }) == "*github.com/jackc/pgx/v5/pgxpool.Pool"
		}
	}
	return false
}
