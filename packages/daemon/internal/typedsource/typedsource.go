// Package typedsource parses and type-checks one package's checked-in Go files for a test that
// walks them. Under Bazel the imports' types come from the export data that Bazel already
// compiled (bazel/go/export_data.bzl), so the test neither builds nor type-checks them again;
// under go test, go/packages loads them.
package typedsource

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/tools/go/packages"
)

// Package is one package's Go files, parsed and type-checked, function bodies included.
type Package struct {
	Fset  *token.FileSet
	Files []*ast.File
	Types *types.Package
	Info  *types.Info
}

// Load parses and type-checks the Go files of the package importPath in dir that the build
// constraints select, with each file that overlay names read from overlay. Under Bazel
// (TEST_SRCDIR is set), the imports' types come from the go_export_data manifest that the
// GO_EXPORT_DATA variable names, as a runfiles path, and a cgo file fails the test as UNKNOWN.
// A package that cannot be read or type-checked fails the test as UNKNOWN.
func Load(t testing.TB, importPath, dir string, overlay map[string][]byte) *Package {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		return loadWithExportData(t, srcdir, importPath, dir, overlay)
	}
	cfg := &packages.Config{Dir: dir, Overlay: overlay,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	loaded, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].Types == nil || loaded[0].TypesInfo == nil || packages.PrintErrors(loaded) != 0 {
		t.Fatalf("UNKNOWN: cannot load the types of %s: %d packages", importPath, len(loaded))
	}
	if loaded[0].PkgPath != importPath {
		t.Fatalf("UNKNOWN: %s holds %s, not %s", dir, loaded[0].PkgPath, importPath)
	}
	return &Package{Fset: loaded[0].Fset, Files: loaded[0].Syntax, Types: loaded[0].Types, Info: loaded[0].TypesInfo}
}

func loadWithExportData(t testing.TB, srcdir, importPath, dir string, overlay map[string][]byte) *Package {
	t.Helper()
	manifest := os.Getenv("GO_EXPORT_DATA")
	if manifest == "" {
		t.Fatalf("UNKNOWN: Bazel declared no export data for %s (GO_EXPORT_DATA is empty)", importPath)
	}
	encoded, err := os.ReadFile(filepath.Join(srcdir, manifest))
	if err != nil {
		t.Fatal(err)
	}
	var exports struct {
		Packages map[string]string `json:"packages"`
		Stdlib   string            `json:"stdlib"`
	}
	if err := json.Unmarshal(encoded, &exports); err != nil {
		t.Fatal(err)
	}
	match, err := build.ImportDir(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(match.CgoFiles) != 0 {
		t.Fatalf("UNKNOWN: %v use cgo, which this walk does not type-check", match.CgoFiles)
	}
	pkg := &Package{Fset: token.NewFileSet(), Info: &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}}
	for _, name := range match.GoFiles {
		path := filepath.Join(dir, name)
		var source any
		if planted, ok := overlay[path]; ok {
			source = planted
		}
		file, err := parser.ParseFile(pkg.Fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		pkg.Files = append(pkg.Files, file)
	}
	lookup := func(path string) (io.ReadCloser, error) {
		if file, ok := exports.Packages[path]; ok {
			return os.Open(filepath.Join(srcdir, file))
		}
		archives, err := filepath.Glob(filepath.Join(srcdir, exports.Stdlib, runtime.GOOS+"_"+runtime.GOARCH+"*", path+".a"))
		if err != nil {
			return nil, err
		}
		if len(archives) != 1 {
			return nil, fmt.Errorf("found %d compiled archives for %s, want exactly one", len(archives), path)
		}
		return os.Open(archives[0])
	}
	config := types.Config{Importer: importer.ForCompiler(pkg.Fset, "gc", lookup)}
	pkg.Types, err = config.Check(importPath, pkg.Fset, pkg.Files, pkg.Info)
	if err != nil {
		t.Fatalf("UNKNOWN: cannot type-check the sources of %s: %v", importPath, err)
	}
	return pkg
}
