package policy

//ci:reads packages/envoy/internal/cipher/policy/lean/README.md TestTheLeanREADMENamesEvaluatesCallTree holds the README's coverage rows to Evaluate's call tree
//ci:reads packages/envoy/internal/cipher/policy/lean/**/*.lean !packages/envoy/internal/cipher/policy/lean/.lake/** TestTheLeanREADMENamesEvaluatesCallTree checks each Lean definition a row names exists
//ci:reads packages/envoy/internal/cipher/record/*.go !packages/envoy/internal/cipher/record/*_test.go TestTheLeanREADMENamesEvaluatesCallTree walks the record functions Evaluate calls

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/leanwire"
)

const (
	policyPath = "github.com/sjawhar/envoy/internal/cipher/policy"
	recordPath = "github.com/sjawhar/envoy/internal/cipher/record"
)

// TestTheLeanREADMENamesEvaluatesCallTree holds lean/README.md to Evaluate's and ProjectRule's
// call tree in packages policy and record, as the type checker resolves each call (a method of an
// interface counts, with no body to walk), and to every non-test file of the two packages: each
// function of the tree has a row naming the Lean definitions that copy it, and each file is named,
// beside the functions it holds or as a file outside the copy with its reason. It needs no Lean
// toolchain; it runs `go list -export` for the packages' dependencies' export data.
func TestTheLeanREADMENamesEvaluatesCallTree(t *testing.T) {
	functions := callTree(t, "Set.Evaluate", "ProjectRule")
	if !slices.Contains(functions, "record.GroupStanding") || !slices.Contains(functions, "Secret.lists") {
		t.Fatalf("the call tree %v misses calls Evaluate makes; the walk resolved too little to judge the README", functions)
	}
	files := append(goFiles(t, "."), prefixed("record.", goFiles(t, "../record"))...)
	leanwire.CheckCoverage(t, "lean/README.md", "lean", functions, files)
}

func prefixed(prefix string, names []string) []string {
	for i := range names {
		names[i] = prefix + names[i]
	}
	return names
}

// goFiles is every non-test Go file of the package in dir.
func goFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			files = append(files, n)
		}
	}
	return files
}

// checked is one package type-checked from its source: its declarations by README name and the
// type checker's record of what each identifier names.
type checked struct {
	decls map[string]*ast.FuncDecl
	info  *types.Info
}

func checkPackage(t *testing.T, fset *token.FileSet, imp types.Importer, path, dir string) checked {
	t.Helper()
	var files []*ast.File
	for _, name := range goFiles(t, dir) {
		f, err := parser.ParseFile(fset, dir+"/"+name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: imp}).Check(path, fset, files, info); err != nil {
		t.Fatalf("type-check %s: %v", path, err)
	}
	c := checked{decls: map[string]*ast.FuncDecl{}, info: info}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				c.decls[declName(fd)] = fd
			}
		}
	}
	return c
}

func declName(fd *ast.FuncDecl) string {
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

// funcName names a function as the README does: Name or Receiver.Name, and record's with
// "record." before it.
func funcName(fn *types.Func) string {
	name := fn.Name()
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		recv := sig.Recv().Type()
		if p, ok := recv.(*types.Pointer); ok {
			recv = p.Elem()
		}
		if n, ok := recv.(*types.Named); ok {
			name = n.Obj().Name() + "." + name
		}
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == recordPath {
		name = "record." + name
	}
	return name
}

// exportImporter imports each dependency from the export data `go list -export` writes for it.
func exportImporter(t *testing.T, fset *token.FileSet) types.Importer {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export", policyPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -export: %v\n%s", err, stderr.String())
	}
	exports := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p struct{ ImportPath, Export string }
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	})
}

// callTree is every function of policy and record that roots call, directly or through others,
// by README name, roots included.
func callTree(t *testing.T, roots ...string) []string {
	t.Helper()
	fset := token.NewFileSet()
	imp := exportImporter(t, fset)
	pkgs := map[string]checked{
		policyPath: checkPackage(t, fset, imp, policyPath, "."),
		recordPath: checkPackage(t, fset, imp, recordPath, "../record"),
	}
	seen := map[string]bool{}
	type item struct {
		pkg  string
		name string
	}
	queue := []item{}
	for _, r := range roots {
		queue = append(queue, item{policyPath, r})
	}
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		key := it.name
		if it.pkg == recordPath {
			key = "record." + strings.TrimPrefix(it.name, "record.")
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		p := pkgs[it.pkg]
		fd := p.decls[strings.TrimPrefix(it.name, "record.")]
		if fd == nil || fd.Body == nil {
			continue // a method of an interface: nothing to walk
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var obj types.Object
			switch f := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				obj = p.info.Uses[f]
			case *ast.SelectorExpr:
				if sel := p.info.Selections[f]; sel != nil {
					obj = sel.Obj()
				} else {
					obj = p.info.Uses[f.Sel]
				}
			}
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil {
				return true
			}
			if path := fn.Pkg().Path(); path == policyPath || path == recordPath {
				name := funcName(fn)
				queue = append(queue, item{path, strings.TrimPrefix(name, "record.")})
			}
			return true
		})
	}
	var names []string
	for k := range seen {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}
