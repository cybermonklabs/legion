package policy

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

	"github.com/sjawhar/envoy/leanwire"
)

const (
	policyPath = "github.com/sjawhar/envoy/internal/cipher/policy"
	recordPath = "github.com/sjawhar/envoy/internal/cipher/record"
	foldPath   = "github.com/sjawhar/envoy/internal/fold"
)

func TestTheLeanREADMENamesEvaluatesCallTree(t *testing.T) {
	functions := callTree(t, "Set.Evaluate", "ProjectRule", "notServed.Error", "notServed.Unwrap")
	for _, want := range []string{"Secret.lists", "Set.Withholds", "record.Groups.Membership", "record.GroupStanding", "fold.ASCII"} {
		if !slices.Contains(functions, want) {
			t.Fatalf("the call tree %v misses %s; the walk resolved too little to judge the README", functions, want)
		}
	}
	files := append(goFiles(t, "."), prefixed("record.", goFiles(t, "../record"))...)
	files = append(files, prefixed("fold.", goFiles(t, "../../fold"))...)
	leanwire.CheckCoverage(t, "lean/README.md", "lean", functions, files)
}

func prefixed(prefix string, names []string) []string {
	for i := range names {
		names[i] = prefix + names[i]
	}
	return names
}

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
	return name
}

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

func callTree(t *testing.T, roots ...string) []string {
	t.Helper()
	fset := token.NewFileSet()
	imp := exportImporter(t, fset)
	pkgs := map[string]checked{
		policyPath: checkPackage(t, fset, imp, policyPath, "."),
		recordPath: checkPackage(t, fset, imp, recordPath, "../record"),
		foldPath:   checkPackage(t, fset, imp, foldPath, "../../fold"),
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
		if it.pkg != policyPath {
			key = it.pkg[strings.LastIndexByte(it.pkg, '/')+1:] + "." + key
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		p := pkgs[it.pkg]
		fd := p.decls[it.name]
		if fd == nil || fd.Body == nil {
			continue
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
			if path := fn.Pkg().Path(); pkgs[path].decls != nil {
				queue = append(queue, item{path, funcName(fn)})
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
