package classify

//ci:reads packages/daemon/internal/classify/lean/README.md TestTheLeanREADMENamesEveryFunction holds the README's coverage rows to this package's functions and the fold's call tree
//ci:reads packages/daemon/internal/classify/lean/**/*.lean !packages/daemon/internal/classify/lean/.lake/** TestTheLeanREADMENamesEveryFunction checks each Lean definition a row names exists
//ci:reads packages/envoy/leanwire/*.lean TestTheLeanREADMENamesEveryFunction reads the wire's Lean definitions beside the copy's

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/leanwire"
)

const (
	classifyPath = "github.com/sjawhar/legion/daemon/internal/classify"
	recordPath   = "github.com/sjawhar/legion/daemon/internal/record"
)

// foldRoots are the fold's exported functions: the ones the workflow, the daemon and the
// projection call to move a pull request's record by a push, a synchronize, a close, a reopen or a
// CI settlement, and the predicates they read of the record (lean/README.md).
var foldRoots = []string{
	"AdvancePullRequestHead", "MovesBy", "NameMove", "ApplyPush", "ApplyPushDropping", "ApplyCheckSettlement", "Reopen",
	"JudgementChanged", "Settled", "HeadRuns", "ChecksConcludedOnHead", "CodeOnItsWay", "ApprovalStands", "ApprovalSetAside",
	"HeadPushKnown", "LateLifecycle", "LatestClock", "RepeatedClose", "ClassifySettlement", "CompareAttemptSets",
	"EffectiveOutcome", "SettlementFor", "ApplySettlement",
}

// TestTheLeanREADMENamesEveryFunction holds lean/README.md to every function and method of this
// package's non-test files, exported or not, and to each of those files: each has a row, which
// names the Lean definitions that copy it, each of which a Lean file defines, or a gap and its
// reason. Every function of the fold's call tree - each function the fold's exported functions
// call, directly or through others, as the type checker resolves each call, record's among them -
// has a row that names its Lean copy, never a gap. It needs no Lean toolchain: it reads the Go and
// the Lean as text, and runs `go list -export` for the packages' dependencies' export data.
func TestTheLeanREADMENamesEveryFunction(t *testing.T) {
	fset, parsed, files := parsePackage(t, ".")
	var functions []string
	for _, fd := range funcDecls(parsed) {
		functions = append(functions, declName(fd))
	}
	if len(functions) == 0 {
		t.Fatal("parsed no function of this package; the parse read nothing rather than an empty package")
	}
	tree := foldCallTree(t, fset, parsed, foldRoots...)
	if !slices.Contains(tree, "redundantSettlement") || !slices.Contains(tree, "record.CommitStatus.StampedWith") || !slices.Contains(tree, "gapPath") {
		t.Fatalf("the call tree %v misses calls the fold makes; the walk resolved too little to judge the README", tree)
	}
	leanwire.CheckCoverage(t, "lean/README.md", "lean", append(slices.Clone(functions), tree...), files)
	for _, fn := range tree {
		if row, ok := readmeRow(t, "lean/README.md", fn); ok && row == "gap" {
			t.Errorf("lean/README.md calls %s a gap, but the fold calls it: the copy must hold it", fn)
		}
	}
}

var readmeRowCell = regexp.MustCompile(`\s*\|\s*`)

// readmeRow is the Lean cell of the README's row of the Go function fn.
func readmeRow(t *testing.T, readme, fn string) (string, bool) {
	t.Helper()
	text, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(text), "\n") {
		cells := readmeRowCell.Split(strings.Trim(strings.TrimSpace(line), "|"), -1)
		if strings.HasPrefix(line, "|") && len(cells) >= 4 && strings.TrimSpace(cells[0]) == "`"+fn+"`" {
			return strings.TrimSpace(cells[2]), true
		}
	}
	return "", false
}

// parsePackage parses every non-test Go file of the package in dir, and names each.
func parsePackage(t *testing.T, dir string) (fset *token.FileSet, files []*ast.File, names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset = token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		names = append(names, name)
	}
	return fset, files, names
}

// funcDecls is every function and method files declare, in their order.
func funcDecls(files []*ast.File) []*ast.FuncDecl {
	var decls []*ast.FuncDecl
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				decls = append(decls, fd)
			}
		}
	}
	return decls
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
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export", classifyPath)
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

// foldCallTree is every function of classify and record that roots call, directly or through
// others, by README name, roots included, as the type checker resolves each call in files. A
// record function is a leaf: the fold calls one record method, and it calls nothing.
func foldCallTree(t *testing.T, fset *token.FileSet, files []*ast.File, roots ...string) []string {
	t.Helper()
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: exportImporter(t, fset)}).Check(classifyPath, fset, files, info); err != nil {
		t.Fatalf("type-check %s: %v", classifyPath, err)
	}
	decls := map[string]*ast.FuncDecl{}
	for _, fd := range funcDecls(files) {
		decls[declName(fd)] = fd
	}
	seen := map[string]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		fd := decls[name]
		if fd == nil || fd.Body == nil {
			continue // record's, or a method of an interface: nothing to walk
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var obj types.Object
			switch f := ast.Unparen(call.Fun).(type) {
			case *ast.Ident:
				obj = info.Uses[f]
			case *ast.IndexExpr: // an instantiated generic function: clone[T](s)
				if id, ok := f.X.(*ast.Ident); ok {
					obj = info.Uses[id]
				}
			case *ast.SelectorExpr:
				if sel := info.Selections[f]; sel != nil {
					obj = sel.Obj()
				} else {
					obj = info.Uses[f.Sel]
				}
			}
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil {
				return true
			}
			if path := fn.Pkg().Path(); path == classifyPath || path == recordPath {
				queue = append(queue, funcName(fn))
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(seen))
}
