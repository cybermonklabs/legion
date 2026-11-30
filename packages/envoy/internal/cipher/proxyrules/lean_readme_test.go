package proxyrules

//ci:reads packages/envoy/internal/cipher/proxyrules/lean/README.md TestTheLeanREADMENamesEveryFunction holds the README's coverage rows to this package's functions
//ci:reads packages/envoy/internal/cipher/proxyrules/lean/**/*.lean !packages/envoy/internal/cipher/proxyrules/lean/.lake/** TestTheLeanREADMENamesEveryFunction checks each Lean definition a row names exists

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/leanwire"
)

// TestTheLeanREADMENamesEveryFunction holds lean/README.md to every function and method of this
// package's non-test files, exported or not, and to each of those files: each has a row, which
// names the Lean definitions that copy it, each of which a Lean file defines, or a gap and its
// reason. It needs no Lean toolchain: it reads the Go and the Lean as text.
func TestTheLeanREADMENamesEveryFunction(t *testing.T) {
	functions, files := packageFunctions(t, ".")
	if len(functions) == 0 {
		t.Fatal("parsed no function of this package; the parse read nothing rather than an empty package")
	}
	leanwire.CheckCoverage(t, "lean/README.md", "lean", functions, files)
}

// packageFunctions is every function of the package in dir, by name, a method as
// Receiver.Name, and every non-test Go file that holds them.
func packageFunctions(t *testing.T, dir string) (functions, files []string) {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, dir+"/"+name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, name)
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			functions = append(functions, funcKey(fd))
		}
	}
	return functions, files
}

// funcKey names a function declaration as the README does: Name, or Receiver.Name.
func funcKey(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	recv := fd.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}
