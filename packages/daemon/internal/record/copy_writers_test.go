package record

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var copyWriterMethods = []string{"PutDispatchIssue", "TakeDispatchRefill"}

type copyWriter struct {
	file, function, method string
}

// Only a reading of Dispatch writes the copy of Dispatch's issues (dispatch://INFRA-3320/spec
// R16), so only the code that writes a reading, and the boot that refills the copy from its
// listing, names a method that writes it. The set below is every such use in the daemon's
// non-test source, read from that source: the mirror's one write (blockers.Mirror.put), which an
// event, a view, the release's read, the periodic turn's re-read and a listing all reach, and
// the boot's refill in reconcileListing, which empties the project's rows in the transaction that
// fills them from the listing. A use added anywhere else is a member the set does not hold, and
// the test fails naming its file and function.
func TestEveryWriterOfTheCopyIsAReading(t *testing.T) {
	want := []copyWriter{
		{file: "internal/blockers/mirror.go", function: "(*Mirror).put", method: "PutDispatchIssue"},
		{file: "internal/daemon/workflow.go", function: "(*workflowRuntime).reconcileListing", method: "TakeDispatchRefill"},
	}
	got := copyWriters(t, filepath.Join("..", ".."), "cmd", "internal")
	for _, writer := range got {
		if !slices.Contains(want, writer) {
			t.Errorf("%s names %s in %s: only a reading of Dispatch writes the copy, through blockers.Mirror.put, and only the boot's refill in reconcileListing empties it",
				writer.file, writer.method, writer.function)
		}
	}
	for _, writer := range want {
		if !slices.Contains(got, writer) {
			t.Errorf("%s names %s nowhere in %s, which the set of the copy's writers holds", writer.file, writer.method, writer.function)
		}
	}
}

func copyWriters(t *testing.T, module string, dirs ...string) []copyWriter {
	t.Helper()
	var writers []copyWriter
	files := 0
	for _, dir := range dirs {
		files += eachDeclaration(t, module, dir, nil, func(file, function string, _ *ast.File, decl ast.Decl) {
			ast.Inspect(decl, func(node ast.Node) bool {
				if sel, ok := node.(*ast.SelectorExpr); ok && slices.Contains(copyWriterMethods, sel.Sel.Name) {
					writers = append(writers, copyWriter{file: file, function: function, method: sel.Sel.Name})
				}
				return true
			})
		})
	}
	if files < 100 {
		t.Fatalf("read %d non-test Go files under %v of %s, want the daemon's whole source", files, dirs, module)
	}
	slices.SortFunc(writers, func(a, b copyWriter) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.function, b.function), cmp.Compare(a.method, b.method))
	})
	return writers
}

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
