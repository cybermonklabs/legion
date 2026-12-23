package record

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// eachDeclaration visits each top-level declaration of non-test Go files under dir; skipDir can
// exclude fixture directories. It passes the module-relative file name, the declaring function
// (or packageLevel), the parsed file with its imports, and the declaration.
func eachDeclaration(t *testing.T, module, dir string, skipDir func(string) bool, visit func(file, function string, parsed *ast.File, decl ast.Decl)) int {
	t.Helper()
	files := 0
	if err := filepath.WalkDir(filepath.Join(module, filepath.FromSlash(dir)), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && skipDir != nil && skipDir(entry.Name()) {
			return filepath.SkipDir
		}
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		files++
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(module, path)
		if err != nil {
			return err
		}
		for _, decl := range parsed.Decls {
			function := packageLevel
			if fn, ok := decl.(*ast.FuncDecl); ok {
				function = functionName(fn)
			}
			visit(filepath.ToSlash(rel), function, parsed, decl)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the Go source under %s: %v", filepath.Join(module, dir), err)
	}
	return files
}

const packageLevel = "a package-level declaration"

// functionName is fn as a reader names it: Name for a function, (*Recv).Name for a method on a
// pointer receiver and Recv.Name for one on a value, with a generic receiver's type parameters
// left out.
func functionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	star, pointer := receiver.(*ast.StarExpr)
	if pointer {
		receiver = star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	name := receiver.(*ast.Ident).Name
	if pointer {
		return "(*" + name + ")." + fn.Name.Name
	}
	return name + "." + fn.Name.Name
}
